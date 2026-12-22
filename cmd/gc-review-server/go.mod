// The server program. It is a separate module so that its libraries are not
// dependencies of the review engine.
module github.com/GoreeCloud/review/cmd/gc-review-server

go 1.27.0

require (
	github.com/GoreeCloud/identity/integrations/oidc/accesstoken v0.0.0-20261222175423-dbe74f7568bc
	github.com/GoreeCloud/review v0.0.0
	github.com/GoreeCloud/review/integrations/goreecloud/identity v0.0.0
	github.com/GoreeCloud/review/server/store/postgres/connect v0.0.0
)

require (
	github.com/go-jose/go-jose/v4 v4.1.9 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/pgx/v5 v5.13.0 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/text v0.41.0 // indirect
)

replace (
	github.com/GoreeCloud/review => ../..
	github.com/GoreeCloud/review/integrations/goreecloud/identity => ../../integrations/goreecloud/identity
	github.com/GoreeCloud/review/server/store/postgres/connect => ../../server/store/postgres/connect
)
