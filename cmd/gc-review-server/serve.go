package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/GoreeCloud/review/integrations/goreecloud/identity"
	"github.com/GoreeCloud/review/server/api"
	"github.com/GoreeCloud/review/server/ingest"
	"github.com/GoreeCloud/review/server/store/postgres"
	"github.com/GoreeCloud/review/server/store/postgres/connect"
)

const (
	startLimit = 30 * time.Second
	// stopLimit is longer than any request may take, so accepted requests finish.
	stopLimit = 25 * time.Second
)

// service is everything needed to answer requests.
type service struct {
	handler http.Handler
	tls     *tls.Config // nil behind a local proxy
	close   func()
}

// prepare checks the configuration against the real database and issuer. The
// server never starts in a state where it could not enforce its rules.
func prepare(ctx context.Context, c config, log *slog.Logger) (*service, error) {
	if len(c.Administrators) == 0 {
		return nil, errors.New("configuration: administrators needs at least one actor ID; use the enroll command to get one")
	}
	s := &service{}
	if !c.BehindLocalProxy {
		// The key must be private; the certificate need not be.
		if _, err := connect.PrivateFile(c.KeyFile); err != nil {
			return nil, fmt.Errorf("key_file: %w", err)
		}
		pair, err := tls.LoadX509KeyPair(c.CertificateFile, c.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("certificate: %w", err)
		}
		if time.Now().After(pair.Leaf.NotAfter) {
			return nil, errors.New("certificate: it has expired")
		}
		s.tls = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	}
	login, err := c.login()
	if err != nil {
		return nil, err
	}
	db, err := connect.Open(c.DatabaseURLFile, "gc-review-server", false)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	s.close = func() { db.Close() }
	fail := func(err error) (*service, error) {
		db.Close()
		return nil, err
	}
	store, err := postgres.New(ctx, db)
	if err != nil {
		return fail(fmt.Errorf("database: %w", err))
	}
	if err := store.CheckServiceLogin(ctx); err != nil {
		return fail(fmt.Errorf("database: %w", err))
	}
	for _, id := range c.Administrators {
		a, err := store.Actor(ctx, id)
		if err != nil || !a.ErasedAt.IsZero() || a.Issuer != c.Identity.Issuer {
			return fail(fmt.Errorf("administrator %s is not enrolled with this issuer", id))
		}
	}
	logins, err := identity.Connect(ctx, login)
	if err != nil {
		return fail(fmt.Errorf("identity: %w", err))
	}
	limiter := api.NewLimiter(logins)
	s.handler, err = api.New(api.Config{Limiter: limiter, Database: store.Ping, Log: log,
		Service: &ingest.Service{Logins: limiter, Rules: store, Store: store, HumanClients: set(c.HumanClients),
			Administrators: set(c.Administrators), Now: time.Now}})
	if err != nil {
		return fail(err)
	}
	return s, nil
}

// serve answers requests until ctx ends, then finishes those already accepted.
func serve(ctx context.Context, c config, log *slog.Logger) error {
	starting, cancel := context.WithTimeout(ctx, startLimit)
	defer cancel()
	s, err := prepare(starting, c, log)
	if err != nil {
		return err
	}
	defer s.close()
	listener, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	server := api.Server(c.Listen, s.handler)
	server.ErrorLog = slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	if s.tls != nil {
		server.TLSConfig = s.tls
	}
	done := make(chan error, 1)
	go func() {
		if s.tls != nil {
			done <- server.ServeTLS(listener, "", "")
		} else {
			done <- server.Serve(listener)
		}
	}()
	log.Info("ready", slog.String("listen", listener.Addr().String()), slog.Bool("tls", s.tls != nil))
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	log.Info("stopping")
	stopping, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), stopLimit)
	defer cancelStop()
	if err := server.Shutdown(stopping); err != nil {
		return fmt.Errorf("some requests did not finish: %w", err)
	}
	log.Info("stopped")
	return nil
}
