// Command gc-review-server runs GoreeCloud Review and gives its operator the few
// tasks that are not available over the network. See docs/SERVER.md.
package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/GoreeCloud/review/server/reviews"
	"github.com/GoreeCloud/review/server/store/postgres"
	"github.com/GoreeCloud/review/server/store/postgres/connect"
)

// notices is made by tools/notices.
//
//go:embed NOTICES.txt
var notices string

const usage = `Usage:
  gc-review-server serve   -config FILE
  gc-review-server check   -config FILE
  gc-review-server enroll  -config FILE -subject ID -name NAME
  gc-review-server migrate -database-url-file FILE
  gc-review-server reindex -config FILE
  gc-review-server export  -database-url-file FILE -actor ID
  gc-review-server erase   -database-url-file FILE -actor ID -confirm ID
  gc-review-server erase   -database-url-file FILE -again LIST
  gc-review-server erased  -database-url-file FILE
  gc-review-server licenses

serve    runs the server
check    checks the configuration, database and issuer, then stops
enroll   registers a person or service and prints their actor ID
migrate  updates the database and its roles; needs the schema owner's login
reindex  verifies every history and corrects the index behind the lists of changes
export   prints everything stored about one actor
erase    permanently removes one actor's details; needs the privacy login.
         -again repeats earlier erasures from a saved list after a restore
erased   lists erased actors; save this list outside the database
licenses prints the licenses of the software in this program

Exit codes: 0 done, 1 failed, 2 wrong usage
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	misuse := func() int {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if len(args) == 0 {
		return misuse()
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	values := map[string]*string{}
	var required []string
	accept := func(names ...string) {
		for _, name := range names {
			values[name] = flags.String(name, "", "")
		}
	}
	need := func(names ...string) {
		accept(names...)
		required = append(required, names...)
	}
	switch args[0] {
	case "serve", "check", "reindex":
		need("config")
	case "enroll":
		need("config", "subject", "name")
	case "migrate", "erased":
		need("database-url-file")
	case "export":
		need("database-url-file", "actor")
	case "erase":
		need("database-url-file")
		accept("actor", "confirm", "again")
	case "licenses":
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		return misuse()
	}
	if flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
		return misuse()
	}
	value := func(name string) string { return *values[name] }
	for _, name := range required {
		if value(name) == "" {
			return misuse()
		}
	}
	// Either one actor, named twice, or a saved list; never both.
	if args[0] == "erase" && (value("again") == "") != (value("actor") != "" && value("confirm") != "") {
		return misuse()
	}
	var err error
	switch args[0] {
	case "licenses":
		_, err = io.WriteString(stdout, notices)
	case "serve", "check":
		var c config
		if c, err = loadConfig(value("config")); err != nil {
			break
		}
		log := slog.New(slog.NewJSONHandler(stderr, nil))
		if args[0] == "serve" {
			err = serve(ctx, c, log)
			break
		}
		limited, cancel := context.WithTimeout(ctx, startLimit)
		defer cancel()
		var s *service
		if s, err = prepare(limited, c, log); err == nil {
			s.close()
			fmt.Fprintln(stdout, "The configuration, database and issuer are ready.")
		}
	case "enroll":
		err = enroll(ctx, value("config"), value("subject"), value("name"), stdout)
	case "erase":
		if value("again") != "" {
			err = eraseAgain(ctx, value("database-url-file"), value("again"), stdout)
		} else if value("actor") != value("confirm") {
			fmt.Fprintln(stderr, "Nothing was erased: -confirm must repeat the same actor ID.")
			return 2
		} else {
			err = erase(ctx, value("database-url-file"), value("actor"), stdout)
		}
	case "reindex":
		err = reindex(ctx, value("config"), stdout)
	case "migrate":
		err = migrate(ctx, value("database-url-file"), stdout)
	case "export":
		err = export(ctx, value("database-url-file"), value("actor"), stdout)
	case "erased":
		err = erased(ctx, value("database-url-file"), stdout)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func migrate(ctx context.Context, urlFile string, out io.Writer) error {
	db, err := connect.Open(urlFile, "gc-review-server migrate", false)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := postgres.Migrate(ctx, db); err != nil {
		return err
	}
	if err := postgres.GrantRoles(ctx, db); err != nil {
		return err
	}
	fmt.Fprintln(out, "The database and its roles are up to date.")
	return nil
}

func open(ctx context.Context, urlFile, purpose string, readOnly bool) (*postgres.Store, func(), error) {
	db, err := connect.Open(urlFile, "gc-review-server "+purpose, readOnly)
	if err != nil {
		return nil, nil, err
	}
	s, err := postgres.New(ctx, db)
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	return s, func() { db.Close() }, nil
}

// enroll uses the configured issuer, so that a typing mistake cannot register
// someone under an issuer that the server does not trust.
func enroll(ctx context.Context, path, subject, name string, out io.Writer) error {
	c, err := loadConfig(path)
	if err != nil {
		return err
	}
	s, done, err := open(ctx, c.DatabaseURLFile, "enroll", false)
	if err != nil {
		return err
	}
	defer done()
	id, err := s.RegisterActor(ctx, c.Identity.Issuer, subject, name)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, id)
	return nil
}

func reindex(ctx context.Context, path string, out io.Writer) error {
	c, err := loadConfig(path)
	if err != nil {
		return err
	}
	s, done, err := open(ctx, c.DatabaseURLFile, "reindex", false)
	if err != nil {
		return err
	}
	defer done()
	r, err := s.Reindex(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%d histories checked, %d index entries corrected.\n", r.Checked, r.Corrected)
	for _, k := range r.Damaged {
		fmt.Fprintf(out, "Damaged: %s %s\n", k.Repository, k.Change)
	}
	if len(r.Damaged) > 0 {
		return fmt.Errorf("%d histories failed verification; do not delete anything, and compare them with the witness", len(r.Damaged))
	}
	return nil
}

type exportedEvent struct {
	Repository string    `json:"repository"`
	Change     string    `json:"change"`
	Kind       string    `json:"kind"`
	At         time.Time `json:"at"`
	Head       string    `json:"head"`
	State      string    `json:"state,omitempty"`
	Check      string    `json:"check,omitempty"`
}

func export(ctx context.Context, urlFile, id string, out io.Writer) error {
	s, done, err := open(ctx, urlFile, "export", true)
	if err != nil {
		return err
	}
	defer done()
	a, err := s.Actor(ctx, id)
	if err != nil {
		return err
	}
	result := struct {
		Actor       string          `json:"actor"`
		Issuer      string          `json:"issuer"`
		Subject     string          `json:"subject"`
		DisplayName string          `json:"display_name"`
		Erased      bool            `json:"erased"`
		Events      []exportedEvent `json:"events"`
	}{a.ID, a.Issuer, a.Subject, a.DisplayName, !a.ErasedAt.IsZero(), []exportedEvent{}}
	if err := s.ActorEvents(ctx, id, func(e reviews.Event) error {
		result.Events = append(result.Events, exportedEvent{e.Revision.Repository, e.Revision.Change, string(e.Kind), e.At, e.Revision.Head, string(e.ReviewState), e.CheckName})
		return nil
	}); err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}

func erase(ctx context.Context, urlFile, id string, out io.Writer) error {
	s, done, err := open(ctx, urlFile, "erase", false)
	if err != nil {
		return err
	}
	defer done()
	if err := s.EraseActor(ctx, id); err != nil {
		return err
	}
	fmt.Fprintln(out, "Erased from the live database. PENDING in backups and archived logs until they expire.\n"+
		"Now save the output of the erased command outside the database, and vacuum goreecloud_review.actors.")
	return nil
}

func eraseAgain(ctx context.Context, urlFile, list string, out io.Writer) error {
	f, err := os.Open(list)
	if err != nil {
		return err
	}
	defer f.Close()
	var ids []string
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		id := strings.TrimSpace(lines.Text())
		if !actorID.MatchString(id) {
			return fmt.Errorf("nothing was erased: line %d is not an actor ID", len(ids)+1)
		}
		ids = append(ids, id)
	}
	if err := lines.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return errors.New("the list is empty")
	}
	s, done, err := open(ctx, urlFile, "erase", false)
	if err != nil {
		return err
	}
	defer done()
	absent := 0
	for _, id := range ids {
		if err := s.EraseActor(ctx, id); errors.Is(err, postgres.ErrUnknownActor) {
			absent++ // enrolled after this backup was made
		} else if err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "%d actors are erased; %d are not in this database.\n", len(ids)-absent, absent)
	return nil
}

func erased(ctx context.Context, urlFile string, out io.Writer) error {
	s, done, err := open(ctx, urlFile, "erased", true)
	if err != nil {
		return err
	}
	defer done()
	ids, err := s.ErasedActors(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		fmt.Fprintln(out, id)
	}
	return nil
}
