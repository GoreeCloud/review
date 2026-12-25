package ingest

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/store/postgres"
)

// ListKind selects one of three lists that never overlap and together hold
// every change the caller has a part in.
type ListKind string

const (
	// ListWaiting holds open changes that need something from the caller now.
	ListWaiting ListKind = "waiting"
	// ListOthers holds the caller's other open changes, drafts included.
	ListOthers ListKind = "others"
	ListClosed ListKind = "closed"
)

const (
	pageSize = 20
	// One request looks at no more than this many entries and verifies no more
	// than this many histories, so a page can be short or empty before the end.
	maxScan  = 200
	maxReads = 50
)

// ListRequest asks for one page. After is Page.Next of the page before it.
type ListRequest struct {
	List  ListKind
	After string
}

// Listed is one change in a list, from its verified history.
type Listed struct {
	Ref
	Target    string
	UpdatedAt time.Time
	// Damaged means the history failed verification. Nothing else is known, and
	// it is never ready.
	Damaged  bool
	Version  uint64
	Snapshot policies.Snapshot
	Decision policies.Decision
	// Waiting says what the change needs from the caller; see rules.Rule.
	Waiting    []string
	AuthorName string
}

// Page is part of a list, newest activity first. More follows unless Next is
// empty, even if this page has no changes.
type Page struct {
	Changes []Listed
	Next    string
}

// List returns the changes that the caller has a part in under the current
// rules. A change that is updated between two requests moves to the top, so
// start again to see it.
func (s *Service) List(ctx context.Context, token string, q ListRequest) (Page, error) {
	_, actor, err := s.login(ctx, token, ScopeRead)
	if err != nil {
		return Page{}, err
	}
	after, ok := parsePosition(q.After)
	if !ok || q.List != ListWaiting && q.List != ListOthers && q.List != ListClosed {
		return Page{}, ErrInvalid
	}
	involved, err := s.Rules.RulesInvolving(ctx, actor)
	if err != nil {
		return Page{}, err
	}
	governing := map[postgres.Target]Rule{}
	var targets []postgres.Target
	for _, r := range involved {
		// The store selects; whether someone has a part is decided here.
		if t := (postgres.Target{Repository: r.Policy.Repository, Name: r.Policy.Target}); r.Involves(actor) {
			governing[t] = r
			targets = append(targets, t)
		}
	}
	entries, err := s.Store.List(ctx, targets, q.List != ListClosed, after, maxScan)
	if err != nil {
		return Page{}, err
	}
	belongs := func(r Rule, snapshot policies.Snapshot, now time.Time) ([]string, bool) {
		waiting := r.Waiting(snapshot, actor, now)
		switch q.List {
		case ListWaiting:
			return waiting, len(waiting) > 0
		case ListOthers:
			return waiting, snapshot.Open && len(waiting) == 0
		}
		return waiting, !snapshot.Open
	}
	page := Page{Changes: []Listed{}}
	names := map[string]string{}
	reads := 0
	for i, e := range entries {
		if len(page.Changes) == pageSize || reads == maxReads {
			page.Next = formatPosition(entries[i-1].Position)
			return page, nil
		}
		rule, ok := governing[postgres.Target{Repository: e.Repository, Name: e.Target}]
		if !ok {
			return Page{}, ErrMisconfigured // never show what the rules do not cover
		}
		if e.Snapshot != nil {
			if _, ok := belongs(rule, *e.Snapshot, s.Now()); !ok {
				continue
			}
		}
		reads++
		item := Listed{Ref: Ref{e.Repository, e.Change}, Target: e.Target, UpdatedAt: e.UpdatedAt, Waiting: []string{}}
		h, _, err := s.Store.Load(ctx, e.Repository, e.Change)
		if errors.Is(err, reviews.ErrIntegrity) {
			// Hiding it would hide the damage, and failing would hide the rest.
			item.Damaged = true
			page.Changes = append(page.Changes, item)
			continue
		}
		if err != nil {
			return Page{}, err
		}
		item.Version, item.Snapshot = h.Snapshot()
		if item.Snapshot.Revision.Target != e.Target {
			continue // the index is wrong; this rule does not govern the change
		}
		now := s.Now()
		if item.Waiting, ok = belongs(rule, item.Snapshot, now); !ok {
			continue // it changed a moment ago, or the index was wrong
		}
		item.Decision = policies.Evaluate(rule.Policy, item.Snapshot, now)
		author := item.Snapshot.Author
		if _, known := names[author]; !known {
			a, err := s.Store.Actor(ctx, author)
			if err != nil {
				return Page{}, err
			}
			names[author] = a.DisplayName
		}
		item.AuthorName = names[author]
		page.Changes = append(page.Changes, item)
	}
	if len(entries) == maxScan {
		page.Next = formatPosition(entries[maxScan-1].Position)
	}
	return page, nil
}

// A position is not secret and not trusted: it only says where to continue, and
// what follows is checked like any other request.
func formatPosition(p postgres.Position) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(p.UpdatedAt.UnixMicro(), 10) + " " + p.Repository + " " + p.Change))
}

func parsePosition(s string) (postgres.Position, bool) {
	if s == "" {
		return postgres.Position{}, true
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	parts := strings.Split(string(raw), " ")
	if err != nil || len(parts) != 3 || !policies.ValidIdentifier(parts[1]) || !policies.ValidIdentifier(parts[2]) {
		return postgres.Position{}, false
	}
	micros, err := strconv.ParseInt(parts[0], 10, 64)
	const year10000 = 253_402_300_800_000_000
	if err != nil || micros < 0 || micros >= year10000 {
		return postgres.Position{}, false
	}
	return postgres.Position{UpdatedAt: time.UnixMicro(micros).UTC(), Repository: parts[1], Change: parts[2]}, true
}
