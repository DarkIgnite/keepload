//go:build !windows

package engine

import "os"

// makeSparse is a no-op: Unix file systems create holes on Truncate already.
func makeSparse(*os.File) {}
