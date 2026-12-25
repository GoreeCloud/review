package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
)

var (
	//go:embed service-role.sql
	serviceRole string
	//go:embed witness-role.sql
	witnessRole string
	//go:embed privacy-role.sql
	privacyRole string
)

// GrantRoles creates the service, witness and privacy roles if needed and gives
// each exactly its own access. Run it as the schema owner after every Migrate;
// repeating it is safe. Granting a role to a login remains the operator's step.
func GrantRoles(ctx context.Context, db *sql.DB) error {
	for _, role := range []string{serviceRole, witnessRole, privacyRole} {
		if _, err := db.ExecContext(ctx, role); err != nil {
			return fmt.Errorf("grant roles: %w", err)
		}
	}
	return nil
}

// ErrExcessiveAccess means the service's login could rewrite or erase records.
var ErrExcessiveAccess = errors.New("database login has more access than the service may have")

// CheckServiceLogin refuses a login that owns the tables, is a superuser or was
// given more than the service role.
func (s *Store) CheckServiceLogin(ctx context.Context) error {
	var excessive bool
	err := s.db.QueryRowContext(ctx, `SELECT
		has_table_privilege('goreecloud_review.events', 'UPDATE, DELETE, TRUNCATE') OR
		has_table_privilege('goreecloud_review.rules', 'UPDATE, DELETE, TRUNCATE') OR
		has_table_privilege('goreecloud_review.changes', 'DELETE, TRUNCATE') OR
		has_table_privilege('goreecloud_review.actors', 'DELETE, TRUNCATE') OR
		has_table_privilege('goreecloud_review.change_index', 'DELETE, TRUNCATE') OR
		has_column_privilege('goreecloud_review.actors', 'subject', 'UPDATE') OR
		has_table_privilege('goreecloud_review.schema_migrations', 'INSERT, UPDATE, DELETE, TRUNCATE') OR
		has_schema_privilege('goreecloud_review', 'CREATE')`).Scan(&excessive)
	if err != nil {
		return fmt.Errorf("check database login: %w", err)
	}
	if excessive {
		return ErrExcessiveAccess
	}
	return nil
}
