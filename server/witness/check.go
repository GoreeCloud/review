package witness

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/GoreeCloud/review/server/reviews"
)

// Source is the review store being witnessed.
type Source interface {
	Changes(ctx context.Context, after reviews.Key, limit int) ([]reviews.Key, error)
	Load(ctx context.Context, repository, change string, anchors ...reviews.Checkpoint) (*reviews.History, reviews.Checkpoint, error)
}

// Failure is one history that could not be confirmed.
type Failure struct {
	Repository string `json:"repository"`
	Change     string `json:"change"`
	Reason     string `json:"reason"`
	// Integrity is true when stored history contradicts what was witnessed or
	// is damaged, and false when it could not be read or recorded.
	Integrity bool `json:"integrity"`
}

// Report describes one complete pass over a store.
type Report struct {
	Checked  int       `json:"checked"`
	Recorded int       `json:"recorded"`
	Failures []Failure `json:"failures"`
}

const pageSize = 500

// Check verifies every stored history against the newest checkpoint witnessed
// for it, and every witnessed history against the store. With record set, it
// then records the new heads of histories that passed; a history that failed
// keeps its old checkpoint, so it keeps failing until someone resolves it.
//
// An error means the pass did not finish and says nothing about the store.
func Check(ctx context.Context, source Source, log *Log, record bool, now func() time.Time) (Report, error) {
	report := Report{Failures: []Failure{}}
	seen := map[reviews.Key]bool{}
	fail := func(k reviews.Key, integrity bool, reason string) {
		report.Failures = append(report.Failures, Failure{k.Repository, k.Change, reason, integrity})
	}
	var after reviews.Key
	for {
		page, err := source.Changes(ctx, after, pageSize)
		if err != nil {
			return Report{}, err
		}
		for _, k := range page {
			if seen[k] {
				return Report{}, fmt.Errorf("store listed %s %s twice", k.Repository, k.Change)
			}
			seen[k] = true
			report.Checked++
			var anchors []reviews.Checkpoint
			if c, ok := log.Latest(k); ok {
				anchors = append(anchors, c)
			}
			_, head, err := source.Load(ctx, k.Repository, k.Change, anchors...)
			if ctx.Err() != nil {
				return Report{}, ctx.Err()
			}
			if err != nil {
				fail(k, errors.Is(err, reviews.ErrIntegrity), err.Error())
				continue
			}
			if !record {
				continue
			}
			fresh, err := log.Record(head, now())
			if errors.Is(err, ErrLog) {
				return Report{}, err
			}
			if err != nil {
				fail(k, errors.Is(err, ErrRegression), err.Error())
			} else if fresh {
				report.Recorded++
			}
		}
		if len(page) < pageSize {
			break
		}
		after = page[len(page)-1]
	}
	for _, k := range log.keys {
		if !seen[k] {
			fail(k, true, "witnessed history is missing from the store")
		}
	}
	return report, nil
}
