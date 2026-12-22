//go:build !unix

package witness

import (
	"errors"
	"os"
)

func lock(*os.File) error { return errors.New("file locking is not supported on this system") }
