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

replace (
	github.com/GoreeCloud/review => ../..
	github.com/GoreeCloud/review/integrations/goreecloud/identity => ../../integrations/goreecloud/identity
	github.com/GoreeCloud/review/server/store/postgres/connect => ../../server/store/postgres/connect
)
