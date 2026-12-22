// Command gc-review-witness keeps checkpoints of review histories outside the
// review database and reports history that was rewritten, shortened, removed or
// replaced by an old backup. Run it on a machine that the database's
// administrator does not control. See docs/WITNESS.md.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/GoreeCloud/review/server/store/postgres"
	"github.com/GoreeCloud/review/server/witness"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Exit codes are stable so that monitoring can tell damage from an outage.
const (
	exitProtected = 0
	exitUnknown   = 1 // could not finish, or could not confirm every history
	exitUsage     = 2
	exitIntegrity = 3 // stored history contradicts what was witnessed
)

const usage = `Usage:
  gc-review-witness init   -log FILE
  gc-review-witness run    -log FILE -database-url-file FILE [-timeout 10m]
  gc-review-witness verify -log FILE -database-url-file FILE [-timeout 10m]
  gc-review-witness status -log FILE [-max-age 2h]

init    starts a new, empty witness log; it never replaces one
run     verifies every history, then records new checkpoints and the outcome
verify  verifies without recording anything, for example after a restore
status  reports the last run; it fails if that run failed or is too old

Exit codes: 0 protected, 1 not confirmed, 2 wrong usage, 3 integrity failure
`

// status is the outcome of the last run, written next to the log.
type status struct {
	Format     int            `json:"format"`
	StartedAt  time.Time      `json:"started_at"`
	FinishedAt time.Time      `json:"finished_at"`
	Protected  bool           `json:"protected"`
	Error      string         `json:"error,omitempty"`
	Report     witness.Report `json:"report"`
}

func (s status) exitCode() int {
	for _, f := range s.Report.Failures {
		if f.Integrity {
			return exitIntegrity
		}
	}
	if s.Protected {
		return exitProtected
	}
	return exitUnknown
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, time.Now))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, now func() time.Time) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	logPath := flags.String("log", "", "")
	var urlFile string
	var timeout, maxAge time.Duration
	switch command {
	case "init":
	case "run", "verify":
		flags.StringVar(&urlFile, "database-url-file", "", "")
		flags.DurationVar(&timeout, "timeout", 10*time.Minute, "")
	case "status":
		flags.DurationVar(&maxAge, "max-age", 2*time.Hour, "")
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return exitProtected
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", command, usage)
		return exitUsage
	}
	if err := flags.Parse(args[1:]); err != nil || *logPath == "" || flags.NArg() > 0 ||
		(command == "run" || command == "verify") && (urlFile == "" || timeout <= 0) || command == "status" && maxAge <= 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	switch command {
	case "init":
		if err := witness.Create(*logPath, now()); err != nil {
			fmt.Fprintln(stderr, err)
			return exitUnknown
		}
		fmt.Fprintln(stdout, "Witness log created. Nothing is protected until the first successful run.")
		return exitProtected
	case "status":
		return showStatus(*logPath, maxAge, now(), stdout, stderr)
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s := status{Format: 1, StartedAt: now().UTC(), Report: witness.Report{Failures: []witness.Failure{}}}
	report, opened, err := pass(ctx, *logPath, urlFile, command == "run", now)
	if err != nil {
		s.Error = err.Error()
	} else {
		s.Report = report
		s.Protected = len(report.Failures) == 0
	}
	s.FinishedAt = now().UTC()
	// Whoever holds the log owns the status, so a failed run always replaces an
	// earlier success. Without the log, "status" fails by itself or reports the
	// run that is holding it.
	if command == "run" && opened {
		if err := saveStatus(statusPath(*logPath), s); err != nil {
			fmt.Fprintf(stderr, "could not save the outcome: %v\n", err)
			s.Protected = false
		}
	}
	describe(s, stdout, stderr)
	return s.exitCode()
}

// pass verifies the store once and also reports whether it could open the log.
func pass(ctx context.Context, logPath, urlFile string, record bool, now func() time.Time) (witness.Report, bool, error) {
	open := witness.ReadLog
	if record {
		open = witness.OpenLog
	}
	log, err := open(logPath)
	if err != nil {
		return witness.Report{}, false, err
	}
	defer log.Close()
	db, err := connect(urlFile)
	if err != nil {
		return witness.Report{}, true, err
	}
	defer db.Close()
	store, err := postgres.New(ctx, db)
	if err != nil {
		return witness.Report{}, true, err
	}
	report, err := witness.Check(ctx, store, log, record, now)
	return report, true, err
}

// connect reads the database URL from a private file, so that a password never
// appears in the process list or environment.
func connect(path string) (*sql.DB, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("database URL file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("database URL file must be a regular file that only its owner can access")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("database URL file: %w", err)
	}
	config, err := pgx.ParseConfig(strings.TrimSpace(string(content)))
	if err != nil {
		// The driver's message can quote parts of the URL.
		return nil, errors.New("database URL file does not contain a valid PostgreSQL URL")
	}
	if err := requireVerifiedTransport(config); err != nil {
		return nil, err
	}
	config.RuntimeParams["default_transaction_read_only"] = "on"
	config.RuntimeParams["application_name"] = "gc-review-witness"
	return stdlib.OpenDB(*config), nil
}

// requireVerifiedTransport refuses any address the driver might try where the
// server is not authenticated: an impostor could show the witness a false
// history. Local connections do not need TLS.
func requireVerifiedTransport(config *pgx.ConnConfig) error {
	verified := func(host string, encrypted, checked bool) bool {
		ip := net.ParseIP(host)
		return strings.HasPrefix(host, "/") || host == "localhost" || ip != nil && ip.IsLoopback() || encrypted && checked
	}
	ok := verified(config.Host, config.TLSConfig != nil, config.TLSConfig != nil && !config.TLSConfig.InsecureSkipVerify)
	for _, f := range config.Fallbacks {
		ok = ok && verified(f.Host, f.TLSConfig != nil, f.TLSConfig != nil && !f.TLSConfig.InsecureSkipVerify)
	}
	if !ok {
		return errors.New("a remote database needs sslmode=verify-full")
	}
	return nil
}

func statusPath(logPath string) string { return logPath + ".status.json" }

func saveStatus(path string, s status) error {
	body, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".status-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(body, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func showStatus(logPath string, maxAge time.Duration, now time.Time, stdout, stderr io.Writer) int {
	if _, err := witness.ReadLog(logPath); err != nil {
		fmt.Fprintln(stderr, err)
		return exitUnknown
	}
	body, err := os.ReadFile(statusPath(logPath))
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(stderr, "Not protected: no run has finished yet.")
		return exitUnknown
	}
	var s status
	if err != nil || json.Unmarshal(body, &s) != nil || s.Format != 1 {
		fmt.Fprintln(stderr, "Not protected: the last outcome cannot be read.")
		return exitUnknown
	}
	describe(s, stdout, stderr)
	code := s.exitCode()
	if age := now.Sub(s.FinishedAt); age > maxAge || age < -time.Minute {
		fmt.Fprintf(stderr, "Not protected: the last run finished at %s, outside the allowed age of %s.\n", s.FinishedAt.Format(time.RFC3339), maxAge)
		if code == exitProtected {
			code = exitUnknown
		}
	}
	return code
}

func describe(s status, stdout, stderr io.Writer) {
	if s.Error != "" {
		fmt.Fprintf(stderr, "Not confirmed: %s\n", s.Error)
		return
	}
	for _, f := range s.Report.Failures {
		label := "UNCONFIRMED"
		if f.Integrity {
			label = "INTEGRITY FAILURE"
		}
		fmt.Fprintf(stderr, "%s %s %s: %s\n", label, f.Repository, f.Change, f.Reason)
	}
	fmt.Fprintf(stdout, "Finished %s: %d histories checked, %d checkpoints recorded, %d failures.\n",
		s.FinishedAt.Format(time.RFC3339), s.Report.Checked, s.Report.Recorded, len(s.Report.Failures))
}
