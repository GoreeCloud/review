// The connection to GoreeCloud Identity. It is a separate module so that token
// handling and its libraries are not dependencies of the review engine.
module github.com/GoreeCloud/review/integrations/goreecloud/identity

go 1.27.0

require (
	github.com/GoreeCloud/identity/integrations/oidc/accesstoken v0.0.0-20261222175423-dbe74f7568bc
	github.com/GoreeCloud/review v0.0.0
	github.com/go-jose/go-jose/v4 v4.1.9
	github.com/jackc/pgx/v5 v5.13.0
)

replace github.com/GoreeCloud/review => ../../..
