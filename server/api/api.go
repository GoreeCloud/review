// Package api offers package ingest over HTTP. It decides nothing itself: every
// request goes through the login and permission checks of package ingest.
//
// The contract is openapi.json, which tests keep in step with this code.
package api

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/GoreeCloud/review/server/ingest"
	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/rules"
	"github.com/GoreeCloud/review/server/store/postgres"
)

//go:embed openapi.json
var contract []byte

const (
	maxBody        = 64 << 10
	maxInFlight    = 64
	requestTimeout = 20 * time.Second
)

// Config is supplied by the server's operator. Service and Limiter are required.
type Config struct {
	Service *ingest.Service
	// Limiter must also be Service.Logins, so that every login is counted.
	Limiter *Limiter
	// Database reports whether the store answers.
	Database func(context.Context) error
	Log      *slog.Logger
}

type server struct {
	Config
	slots chan struct{}
}

type route struct {
	method, path string
	handle       func(*server, *http.Request) (int, any, error)
	request      any // body type, nil for none
}

var routes = []route{
	{"POST", "/v1/changes", (*server).open, openBody{}},
	{"GET", "/v1/changes", (*server).list, nil},
	{"GET", "/v1/change", (*server).view, nil},
	{"POST", "/v1/decisions", (*server).decide, decisionBody{}},
	{"POST", "/v1/checks", (*server).check, checkBody{}},
	{"POST", "/v1/observations/revision", (*server).revision, revisionBody{}},
	{"POST", "/v1/observations/status", (*server).status, statusBody{}},
	{"POST", "/v1/observations/candidate", (*server).candidate, candidateBody{}},
	{"GET", "/v1/rule", (*server).getRule, nil},
	{"PUT", "/v1/rule", (*server).putRule, ruleBody{}},
}

// New returns the API. Serve it only behind TLS, on a private network, with the
// limits of Server.
func New(c Config) (http.Handler, error) {
	if c.Service == nil || c.Limiter == nil || c.Service.Logins != ingest.Authenticator(c.Limiter) || c.Database == nil || c.Log == nil {
		return nil, errors.New("incomplete API configuration")
	}
	s := &server{c, make(chan struct{}, maxInFlight)}
	mux := http.NewServeMux()
	for _, r := range routes {
		mux.HandleFunc(r.method+" "+r.path, s.serve(r))
	}
	mux.HandleFunc("GET /v1/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		headers(w)
		w.Header().Set("Content-Type", "application/json")
		w.Write(contract)
	})
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, map[string]bool{"live": true}) })
	mux.HandleFunc("GET /readyz", s.ready)
	// Also answers a known path with another method.
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		refuse(w, problem{Status: http.StatusNotFound, Code: "no_such_operation", Title: "There is no such operation."})
	})
	return mux, nil
}

// Server returns an HTTP server with limits against slow or oversized requests.
func Server(address string, h http.Handler) *http.Server {
	return &http.Server{Addr: address, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
}

func (s *server) serve(r route) http.HandlerFunc {
	return func(w http.ResponseWriter, q *http.Request) {
		started, id := time.Now(), rand.Text()
		w.Header().Set("Request-Id", id)
		var status int
		var err error
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
			ctx, cancel := context.WithTimeout(q.Context(), requestTimeout)
			defer cancel()
			q = q.WithContext(ctx)
			q.Body = http.MaxBytesReader(w, q.Body, maxBody)
			var body any
			if status, body, err = r.handle(s, q); err == nil {
				reply(w, status, body)
			}
		default:
			err = errFull
		}
		level := slog.LevelInfo
		attributes := []slog.Attr{slog.String("request", id), slog.String("operation", r.method+" "+r.path), slog.Duration("took", time.Since(started))}
		if err != nil {
			p := describe(err)
			refuse(w, p)
			status = p.Status
			attributes = append(attributes, slog.String("code", p.Code))
			// Only faults carry detail, and only in the server's own log.
			if p.Status >= 500 {
				level = slog.LevelError
				attributes = append(attributes, slog.String("cause", err.Error()))
			}
		}
		s.Log.LogAttrs(q.Context(), level, "request", append(attributes, slog.Int("status", status))...)
	}
}

func headers(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func reply(w http.ResponseWriter, status int, body any) {
	headers(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// problem is an RFC 9457 answer. Code is stable; Title is for people.
type problem struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
	Title  string `json:"title"`
}

func refuse(w http.ResponseWriter, p problem) {
	headers(w)
	w.Header().Set("Content-Type", "application/problem+json")
	switch p.Code {
	case "login_refused":
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	case "insufficient_scope":
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
	case "busy", "rate_limited", "login_unavailable", "outcome_unknown":
		w.Header().Set("Retry-After", "2")
	}
	w.WriteHeader(p.Status)
	json.NewEncoder(w).Encode(p)
}

var (
	errBody    = errors.New("unusable body")
	errType    = errors.New("wrong content type")
	errTooLong = errors.New("body too large")
	errFull    = errors.New("too many requests at once")
)

// problems is searched in order, so more specific errors come first.
var problems = []struct {
	err error
	problem
}{
	{errType, problem{415, "json_required", "Send the request as application/json."}},
	{errTooLong, problem{413, "too_large", "The request is too large."}},
	{errBody, problem{400, "malformed", "The request is missing something, or has something that does not belong."}},
	{errFull, problem{503, "busy", "The server is busy. Send the same request again shortly."}},
	{ErrRateLimited, problem{429, "rate_limited", "Too many requests. Wait a moment, then try again."}},
	{ingest.ErrUnauthenticated, problem{401, "login_refused", "Sign in again."}},
	{ingest.ErrUnavailable, problem{503, "login_unavailable", "Your sign-in cannot be checked right now. Nothing was changed."}},
	{ingest.ErrInsufficientScope, problem{403, "insufficient_scope", "This sign-in does not include permission for this."}},
	{ingest.ErrForbidden, problem{403, "forbidden", "You are not allowed to do this."}},
	{ingest.ErrNotFound, problem{404, "not_found", "Not found, or you have no part in it."}},
	{ingest.ErrStale, problem{409, "stale", "This has changed since you looked. Read it again, then decide."}},
	{ingest.ErrConflict, problem{409, "event_id_used", "This event ID was already used for something else."}},
	{reviews.ErrLimit, problem{409, "history_full", "This change has reached the largest history allowed."}},
	{ingest.ErrInvalid, problem{422, "invalid", "This request is not valid for the current state."}},
	{ingest.ErrBusy, problem{503, "busy", "The server is busy. Send the same request again shortly."}},
	{postgres.ErrOutcomeUnknown, problem{503, "outcome_unknown", "It is not known whether this was saved. Send the same request again; it cannot be saved twice."}},
}

func describe(err error) problem {
	for _, p := range problems {
		if errors.Is(err, p.err) {
			return p.problem
		}
	}
	// Includes damaged history and misconfiguration. The log has the cause.
	return problem{500, "internal", "Something went wrong on the server."}
}

// token returns the bearer token, or nothing if there is not exactly one.
func token(q *http.Request) string {
	values := q.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, value, _ := strings.Cut(values[0], " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return value
}

// decode requires one JSON object with exactly the fields of T: none missing,
// none null, none extra. A forgotten "passed" must not mean false.
func decode[T any](q *http.Request) (T, error) {
	var out T
	if kind, _, err := mime.ParseMediaType(q.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		return out, errType
	}
	raw, err := io.ReadAll(q.Body)
	if err != nil {
		var tooLong *http.MaxBytesError
		if errors.As(err, &tooLong) {
			return out, errTooLong
		}
		return out, errBody
	}
	var present map[string]json.RawMessage
	if json.Unmarshal(raw, &present) != nil || json.Unmarshal(raw, &out) != nil {
		return out, errBody
	}
	names := fields(reflect.TypeFor[T]())
	for _, name := range names {
		if value, ok := present[name]; !ok || string(value) == "null" {
			return out, errBody
		}
	}
	if len(present) != len(names) {
		return out, errBody
	}
	return out, nil
}

func fields(t reflect.Type) []string {
	names := make([]string, t.NumField())
	for i := range names {
		names[i] = t.Field(i).Tag.Get("json")
	}
	return names
}

// query requires exactly these parameters, once each.
func query(q *http.Request, names ...string) ([]string, error) {
	values := q.URL.Query()
	out := make([]string, len(names))
	for i, name := range names {
		if len(values[name]) != 1 || values[name][0] == "" {
			return nil, errBody
		}
		out[i] = values[name][0]
	}
	if len(values) != len(names) {
		return nil, errBody
	}
	return out, nil
}

type openBody struct {
	EventID    string `json:"event_id"`
	Repository string `json:"repository"`
	Change     string `json:"change"`
	Target     string `json:"target"`
	Head       string `json:"head"`
	Base       string `json:"base"`
	Draft      bool   `json:"draft"`
}

type decisionBody struct {
	EventID    string `json:"event_id"`
	Repository string `json:"repository"`
	Change     string `json:"change"`
	Epoch      uint64 `json:"review_epoch"`
	Head       string `json:"head"`
	State      string `json:"state"`
}

type checkBody struct {
	EventID    string `json:"event_id"`
	Repository string `json:"repository"`
	Change     string `json:"change"`
	Epoch      uint64 `json:"check_epoch"`
	Head       string `json:"head"`
	Candidate  string `json:"candidate"`
	Name       string `json:"name"`
	Passed     bool   `json:"passed"`
}

type revisionBody struct {
	EventID    string `json:"event_id"`
	Repository string `json:"repository"`
	Change     string `json:"change"`
	Epoch      uint64 `json:"review_epoch"`
	Head       string `json:"head"`
	Base       string `json:"base"`
}

type statusBody struct {
	EventID    string `json:"event_id"`
	Repository string `json:"repository"`
	Change     string `json:"change"`
	Epoch      uint64 `json:"review_epoch"`
	Open       bool   `json:"open"`
	Draft      bool   `json:"draft"`
	Conflicted bool   `json:"conflicted"`
}

type candidateBody struct {
	EventID    string `json:"event_id"`
	Repository string `json:"repository"`
	Change     string `json:"change"`
	Epoch      uint64 `json:"check_epoch"`
	Head       string `json:"head"`
	Candidate  string `json:"candidate"`
}

type ruleBody struct {
	Repository            string                        `json:"repository"`
	Target                string                        `json:"target"`
	ExpectedVersion       uint64                        `json:"expected_version"`
	MinimumHumans         int                           `json:"minimum_humans"`
	MaxEvidenceAgeSeconds int64                         `json:"max_evidence_age_seconds"`
	Reviewers             map[string]policies.ActorKind `json:"reviewers"`
	RequiredChecks        map[string]string             `json:"required_checks"`
	Authors               []string                      `json:"authors"`
	Observers             []string                      `json:"observers"`
	Readers               []string                      `json:"readers"`
}

type receiptReply struct {
	EventID         string `json:"event_id"`
	Version         uint64 `json:"version"`
	AlreadyRecorded bool   `json:"already_recorded"`
}

// recorded answers 201 for a new event and 200 for a repeated request.
func recorded(r ingest.Receipt, err error) (int, any, error) {
	status := http.StatusCreated
	if r.AlreadyRecorded {
		status = http.StatusOK
	}
	return status, receiptReply{r.EventID, r.Version, r.AlreadyRecorded}, err
}

func (s *server) open(q *http.Request) (int, any, error) {
	b, err := decode[openBody](q)
	if err != nil {
		return 0, nil, err
	}
	return recorded(s.Service.Open(q.Context(), token(q), ingest.OpenRequest{EventID: b.EventID, Ref: ingest.Ref{Repository: b.Repository, Change: b.Change},
		Target: b.Target, Head: b.Head, Base: b.Base, Draft: b.Draft}))
}

func (s *server) decide(q *http.Request) (int, any, error) {
	b, err := decode[decisionBody](q)
	if err != nil {
		return 0, nil, err
	}
	return recorded(s.Service.Decide(q.Context(), token(q), ingest.DecisionRequest{EventID: b.EventID, Ref: ingest.Ref{Repository: b.Repository, Change: b.Change},
		Epoch: b.Epoch, Head: b.Head, State: policies.ReviewState(b.State)}))
}

func (s *server) check(q *http.Request) (int, any, error) {
	b, err := decode[checkBody](q)
	if err != nil {
		return 0, nil, err
	}
	return recorded(s.Service.RecordCheck(q.Context(), token(q), ingest.CheckRequest{EventID: b.EventID, Ref: ingest.Ref{Repository: b.Repository, Change: b.Change},
		Epoch: b.Epoch, Head: b.Head, Candidate: b.Candidate, Name: b.Name, Passed: b.Passed}))
}

func (s *server) revision(q *http.Request) (int, any, error) {
	b, err := decode[revisionBody](q)
	if err != nil {
		return 0, nil, err
	}
	return recorded(s.Service.ObserveRevision(q.Context(), token(q), ingest.ObserveRevisionRequest{EventID: b.EventID,
		Ref: ingest.Ref{Repository: b.Repository, Change: b.Change}, Epoch: b.Epoch, Head: b.Head, Base: b.Base}))
}

func (s *server) status(q *http.Request) (int, any, error) {
	b, err := decode[statusBody](q)
	if err != nil {
		return 0, nil, err
	}
	return recorded(s.Service.ObserveStatus(q.Context(), token(q), ingest.ObserveStatusRequest{EventID: b.EventID,
		Ref: ingest.Ref{Repository: b.Repository, Change: b.Change}, Epoch: b.Epoch, Open: b.Open, Draft: b.Draft, Conflicted: b.Conflicted}))
}

func (s *server) candidate(q *http.Request) (int, any, error) {
	b, err := decode[candidateBody](q)
	if err != nil {
		return 0, nil, err
	}
	return recorded(s.Service.ObserveCandidate(q.Context(), token(q), ingest.ObserveCandidateRequest{EventID: b.EventID,
		Ref: ingest.Ref{Repository: b.Repository, Change: b.Change}, Epoch: b.Epoch, Head: b.Head, Candidate: b.Candidate}))
}

type reviewReply struct {
	Actor      string    `json:"actor"`
	Name       string    `json:"name"`
	State      string    `json:"state"`
	Head       string    `json:"head"`
	Current    bool      `json:"current"`
	ObservedAt time.Time `json:"observed_at"`
}

type checkReply struct {
	Name       string    `json:"name"`
	Producer   string    `json:"producer"`
	Passed     bool      `json:"passed"`
	ObservedAt time.Time `json:"observed_at"`
}

type changeReply struct {
	Repository    string        `json:"repository"`
	Change        string        `json:"change"`
	Target        string        `json:"target"`
	Head          string        `json:"head"`
	Base          string        `json:"base"`
	Candidate     string        `json:"candidate"`
	PolicyVersion uint64        `json:"policy_version"`
	Author        string        `json:"author"`
	AuthorName    string        `json:"author_name"`
	Open          bool          `json:"open"`
	Draft         bool          `json:"draft"`
	Conflicted    bool          `json:"conflicted"`
	Version       uint64        `json:"version"`
	ReviewEpoch   uint64        `json:"review_epoch"`
	CheckEpoch    uint64        `json:"check_epoch"`
	Reviews       []reviewReply `json:"reviews"`
	Checks        []checkReply  `json:"checks"`
	Ready         bool          `json:"ready"`
	Blockers      []string      `json:"blockers"`
	Approvals     int           `json:"human_approvals"`
}

func (s *server) view(q *http.Request) (int, any, error) {
	p, err := query(q, "repository", "change")
	if err != nil {
		return 0, nil, err
	}
	v, err := s.Service.View(q.Context(), token(q), ingest.Ref{Repository: p[0], Change: p[1]})
	if err != nil {
		return 0, nil, err
	}
	r := v.Snapshot.Revision
	out := changeReply{Repository: r.Repository, Change: r.Change, Target: r.Target, Head: r.Head, Base: r.Base, Candidate: v.Snapshot.Candidate,
		PolicyVersion: r.PolicyVersion, Author: v.Snapshot.Author, AuthorName: v.Names[v.Snapshot.Author], Open: v.Snapshot.Open, Draft: v.Snapshot.Draft,
		Conflicted: v.Snapshot.Conflicted, Version: v.Version, ReviewEpoch: v.ReviewEpoch, CheckEpoch: v.CheckEpoch, Reviews: []reviewReply{},
		Checks: []checkReply{}, Ready: v.Decision.Ready, Blockers: v.Decision.Reasons, Approvals: v.Decision.HumanApprovals}
	for _, e := range v.Snapshot.Reviews {
		out.Reviews = append(out.Reviews, reviewReply{e.Actor, v.Names[e.Actor], string(e.State), e.Revision.Head, e.Revision == r, e.ObservedAt})
	}
	for _, e := range v.Snapshot.Checks {
		out.Checks = append(out.Checks, checkReply{e.Name, e.Producer, e.Passed, e.ObservedAt})
	}
	return http.StatusOK, out, nil
}

type listedReply struct {
	Repository string    `json:"repository"`
	Change     string    `json:"change"`
	Target     string    `json:"target"`
	UpdatedAt  time.Time `json:"updated_at"`
	Damaged    bool      `json:"damaged"`
	Version    uint64    `json:"version"`
	Head       string    `json:"head"`
	Author     string    `json:"author"`
	AuthorName string    `json:"author_name"`
	Open       bool      `json:"open"`
	Draft      bool      `json:"draft"`
	Conflicted bool      `json:"conflicted"`
	Waiting    []string  `json:"waiting_for_you"`
	Ready      bool      `json:"ready"`
	Blockers   []string  `json:"blockers"`
	Approvals  int       `json:"human_approvals"`
}

type listReply struct {
	Changes []listedReply `json:"changes"`
	Next    string        `json:"next"`
}

func (s *server) list(q *http.Request) (int, any, error) {
	names := []string{"list"}
	if q.URL.Query().Has("after") {
		names = append(names, "after")
	}
	p, err := query(q, names...)
	if err != nil {
		return 0, nil, err
	}
	request := ingest.ListRequest{List: ingest.ListKind(p[0])}
	if len(p) == 2 {
		request.After = p[1]
	}
	page, err := s.Service.List(q.Context(), token(q), request)
	if err != nil {
		return 0, nil, err
	}
	out := listReply{Changes: []listedReply{}, Next: page.Next}
	damaged := 0
	for _, c := range page.Changes {
		r := listedReply{Repository: c.Repository, Change: c.Change, Target: c.Target, UpdatedAt: c.UpdatedAt, Damaged: c.Damaged, Version: c.Version,
			Head: c.Snapshot.Revision.Head, Author: c.Snapshot.Author, AuthorName: c.AuthorName, Open: c.Snapshot.Open, Draft: c.Snapshot.Draft,
			Conflicted: c.Snapshot.Conflicted, Waiting: c.Waiting, Ready: c.Decision.Ready, Blockers: c.Decision.Reasons, Approvals: c.Decision.HumanApprovals}
		if c.Damaged {
			damaged++
			r.Blockers = []string{"history_damaged"}
		}
		out.Changes = append(out.Changes, r)
	}
	if damaged > 0 {
		s.Log.LogAttrs(q.Context(), slog.LevelError, "damaged histories in a list", slog.Int("count", damaged))
	}
	return http.StatusOK, out, nil
}

type ruleReply struct {
	Repository            string                        `json:"repository"`
	Target                string                        `json:"target"`
	Version               uint64                        `json:"version"`
	MinimumHumans         int                           `json:"minimum_humans"`
	MaxEvidenceAgeSeconds int64                         `json:"max_evidence_age_seconds"`
	Reviewers             map[string]policies.ActorKind `json:"reviewers"`
	RequiredChecks        map[string]string             `json:"required_checks"`
	Authors               []string                      `json:"authors"`
	Observers             []string                      `json:"observers"`
	Readers               []string                      `json:"readers"`
}

func (s *server) getRule(q *http.Request) (int, any, error) {
	p, err := query(q, "repository", "target")
	if err != nil {
		return 0, nil, err
	}
	r, err := s.Service.Rule(q.Context(), token(q), p[0], p[1])
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, ruleReply{r.Policy.Repository, r.Policy.Target, r.Policy.Version, r.Policy.MinimumHumans, int64(r.Policy.MaxEvidenceAge / time.Second),
		r.Policy.Reviewers, r.Policy.RequiredChecks, rules.Members(r.Authors), rules.Members(r.Observers), rules.Members(r.Readers)}, nil
}

type versionReply struct {
	Version         uint64 `json:"version"`
	AlreadyRecorded bool   `json:"already_recorded"`
}

func (s *server) putRule(q *http.Request) (int, any, error) {
	b, err := decode[ruleBody](q)
	if err != nil {
		return 0, nil, err
	}
	const month = int64(30 * 24 * time.Hour / time.Second)
	if b.MaxEvidenceAgeSeconds < 1 || b.MaxEvidenceAgeSeconds > month {
		return 0, nil, ingest.ErrInvalid // before the multiplication below can overflow
	}
	version, already, err := s.Service.SetRule(q.Context(), token(q), ingest.Rule{
		Policy: policies.Policy{Repository: b.Repository, Target: b.Target, MinimumHumans: b.MinimumHumans, Reviewers: b.Reviewers,
			RequiredChecks: b.RequiredChecks, MaxEvidenceAge: time.Duration(b.MaxEvidenceAgeSeconds) * time.Second},
		Authors: rules.Set(b.Authors), Observers: rules.Set(b.Observers), Readers: rules.Set(b.Readers)}, b.ExpectedVersion)
	return http.StatusOK, versionReply{version, already}, err
}

// ready reports outages without detail, for a private monitor.
func (s *server) ready(w http.ResponseWriter, q *http.Request) {
	ctx, cancel := context.WithTimeout(q.Context(), 3*time.Second)
	defer cancel()
	checks := map[string]string{"database": "ok", "login": "ok"}
	status := http.StatusOK
	if err := s.Database(ctx); err != nil {
		checks["database"], status = "unavailable", http.StatusServiceUnavailable
		s.Log.LogAttrs(ctx, slog.LevelError, "not ready", slog.String("cause", err.Error()))
	}
	if s.Limiter.failing() {
		checks["login"], status = "unavailable", http.StatusServiceUnavailable
	}
	reply(w, status, checks)
}
