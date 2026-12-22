// The witness command. It is a separate module so that the database driver is
// not a dependency of the review engine.
module github.com/GoreeCloud/review/tools/witness

go 1.27.0

require (
	github.com/GoreeCloud/review v0.0.0
	github.com/GoreeCloud/review/server/store/postgres/connect v0.0.0
)

replace (
	github.com/GoreeCloud/review => ../..
	github.com/GoreeCloud/review/server/store/postgres/connect => ../../server/store/postgres/connect
)
