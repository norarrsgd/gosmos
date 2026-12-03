//go:build unix && !darwin

package securepath

import "os"

func checkACL(string, *os.File, bool) error { return nil }
