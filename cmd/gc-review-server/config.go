package main

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/GoreeCloud/identity/integrations/oidc/accesstoken"
	"github.com/GoreeCloud/review/integrations/goreecloud/identity"
	"github.com/GoreeCloud/review/server/store/postgres/connect"
)

// config is the operator's file. It names secrets but never contains one.
type config struct {
	// Listen is an IP address and port.
	Listen string `json:"listen"`
	// CertificateFile and KeyFile turn on TLS. Without them BehindLocalProxy
	// must be true and Listen must be a loopback address.
	CertificateFile  string `json:"certificate_file"`
	KeyFile          string `json:"key_file"`
	BehindLocalProxy bool   `json:"behind_local_proxy"`
	DatabaseURLFile  string `json:"database_url_file"`
	Identity         struct {
		Issuer     string `json:"issuer"`
		SecretFile string `json:"secret_file"`
		// CAFile replaces the system's trusted authorities for the issuer.
		CAFile         string   `json:"ca_file"`
		PersonClients  []string `json:"person_clients"`
		ServiceClients []string `json:"service_clients"`
	} `json:"identity"`
	// HumanClients are the person clients that ask someone to confirm each
	// decision. Never list one that an agent or script can operate.
	HumanClients []string `json:"human_clients"`
	// Administrators are actor IDs that may change rules.
	Administrators []string `json:"administrators"`
}

var (
	actorID = regexp.MustCompile(`^actor-[a-z2-7]{26}$`)
	// clientID is GoreeCloud Identity's own rule for client IDs.
	clientID = regexp.MustCompile(`^[a-z][a-z0-9-]{2,63}$`)
)

// loadConfig reads and checks everything that can be checked without a network.
func loadConfig(path string) (config, error) {
	var c config
	f, err := os.Open(path)
	if err != nil {
		return c, fmt.Errorf("configuration: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return c, fmt.Errorf("configuration: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return c, errors.New("configuration: must be a regular file that others cannot change")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 64<<10+1))
	if err != nil || len(raw) > 64<<10 {
		return c, errors.New("configuration: unreadable or too large")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, fmt.Errorf("configuration: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return c, errors.New("configuration: more than one value")
	}
	if err := c.check(); err != nil {
		return c, fmt.Errorf("configuration: %w", err)
	}
	return c, nil
}

func (c config) check() error {
	host, _, err := net.SplitHostPort(c.Listen)
	ip := net.ParseIP(host)
	if err != nil || ip == nil {
		return errors.New("listen must be an IP address and port")
	}
	if c.BehindLocalProxy {
		if c.CertificateFile != "" || c.KeyFile != "" {
			return errors.New("behind_local_proxy cannot be combined with a certificate")
		}
		if !ip.IsLoopback() {
			return errors.New("behind_local_proxy needs a loopback listen address, because it has no encryption")
		}
	} else if c.CertificateFile == "" || c.KeyFile == "" {
		return errors.New("certificate_file and key_file are required unless behind_local_proxy is true")
	}
	for name, path := range map[string]string{"certificate_file": c.CertificateFile, "key_file": c.KeyFile, "database_url_file": c.DatabaseURLFile,
		"identity.secret_file": c.Identity.SecretFile, "identity.ca_file": c.Identity.CAFile} {
		if path != "" && !filepath.IsAbs(path) {
			return fmt.Errorf("%s must be an absolute path", name)
		}
	}
	if c.DatabaseURLFile == "" || c.Identity.SecretFile == "" || c.Identity.Issuer == "" {
		return errors.New("database_url_file, identity.issuer and identity.secret_file are required")
	}
	all := slices.Concat(c.Identity.PersonClients, c.Identity.ServiceClients)
	for _, id := range all {
		if !clientID.MatchString(id) {
			return fmt.Errorf("client %q is not a valid client ID", id)
		}
	}
	if repeated(all) {
		return errors.New("a client is listed twice; each is either a person client or a service client")
	}
	if len(c.HumanClients) == 0 || repeated(c.HumanClients) {
		return errors.New("human_clients needs at least one client, each once")
	}
	for _, id := range c.HumanClients {
		if !slices.Contains(c.Identity.PersonClients, id) {
			return fmt.Errorf("human client %q is not one of the person_clients", id)
		}
	}
	for _, id := range c.Administrators {
		if !actorID.MatchString(id) {
			return fmt.Errorf("administrator %q is not an actor ID; use the enroll command to get one", id)
		}
	}
	if repeated(c.Administrators) {
		return errors.New("an administrator is listed twice")
	}
	return nil
}

func repeated(list []string) bool {
	s := slices.Sorted(slices.Values(list))
	return len(slices.Compact(s)) != len(list)
}

func set(list []string) map[string]bool {
	m := map[string]bool{}
	for _, v := range list {
		m[v] = true
	}
	return m
}

// login builds the verifier configuration, reading the secret from its file.
func (c config) login() (accesstoken.Config, error) {
	secret, err := connect.PrivateFile(c.Identity.SecretFile)
	if err != nil {
		return accesstoken.Config{}, fmt.Errorf("identity secret: %w", err)
	}
	callers := map[string]accesstoken.CallerType{}
	for _, id := range c.Identity.PersonClients {
		callers[id] = accesstoken.Person
	}
	for _, id := range c.Identity.ServiceClients {
		callers[id] = accesstoken.Service
	}
	out := accesstoken.Config{Issuer: c.Identity.Issuer, Audience: identity.Audience, Secret: secret, Callers: callers}
	if c.Identity.CAFile != "" {
		pem, err := os.ReadFile(c.Identity.CAFile)
		if err != nil {
			return accesstoken.Config{}, fmt.Errorf("identity ca_file: %w", err)
		}
		out.RootCAs = x509.NewCertPool()
		if !out.RootCAs.AppendCertsFromPEM(pem) {
			return accesstoken.Config{}, errors.New("identity ca_file: no certificate found")
		}
	}
	return out, nil
}
