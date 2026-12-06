//go:build !unix && !windows

package main

import (
	"errors"
	"os"
)

func openCorpusSource(_ *os.Root, _ *os.File, _ string) (*os.File, error) {
	return nil, errors.ErrUnsupported
}
