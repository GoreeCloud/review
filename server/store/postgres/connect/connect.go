// Package connect opens PostgreSQL pools for Review's programs. It is a separate
// module so that the database driver is not a dependency of the review engine.
package connect

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// PrivateFile reads a small file that only its owner can access, so that a
// secret never appears in the process list or environment.
func PrivateFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s must be a regular file that only its owner can access", path)
	}
	if info.Size() > 64<<10 {
		return "", fmt.Errorf("%s is too large", path)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if value := strings.TrimSpace(string(content)); value != "" {
		return value, nil
	}
	return "", fmt.Errorf("%s is empty", path)
}

// Open reads a database URL from a private file and prepares a pool. It does not
// contact the server. A read-only pool refuses every write.
func Open(path, application string, readOnly bool) (*sql.DB, error) {
	content, err := PrivateFile(path)
	if err != nil {
		return nil, fmt.Errorf("database URL file: %w", err)
	}
	config, err := pgx.ParseConfig(content)
	if err != nil {
		// The driver's message can quote parts of the URL.
		return nil, errors.New("database URL file does not contain a valid PostgreSQL URL")
	}
	if err := requireVerifiedTransport(config); err != nil {
		return nil, err
	}
	if readOnly {
		config.RuntimeParams["default_transaction_read_only"] = "on"
	}
	config.RuntimeParams["application_name"] = application
	return stdlib.OpenDB(*config), nil
}

// requireVerifiedTransport refuses any address the driver might try where the
// server is not authenticated: an impostor could show a false history. Local
// connections do not need TLS.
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
