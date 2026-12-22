// The connection to GoreeCloud Identity. It is a separate module so that token
// handling and its libraries are not dependencies of the review engine.
module github.com/GoreeCloud/review/integrations/goreecloud/identity

go 1.27.0

require (
	github.com/GoreeCloud/mesh/examples/mesh-identity-go v0.0.0-20261222100121-62e919c6614f
	github.com/GoreeCloud/review v0.0.0
	github.com/go-jose/go-jose/v4 v4.1.9
	github.com/jackc/pgx/v5 v5.13.0
)

require (
	github.com/GoreeCloud/mesh/examples/mesh-core-go v0.0.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/text v0.41.0 // indirect
)

replace github.com/GoreeCloud/review => ../../..

// The verifier's own module file points to this module by local path.
replace github.com/GoreeCloud/mesh/examples/mesh-core-go => github.com/GoreeCloud/mesh/examples/mesh-core-go v0.0.0-20261222100121-62e919c6614f
