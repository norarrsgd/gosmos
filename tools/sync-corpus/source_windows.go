package main

import (
	"os"

	"golang.org/x/sys/windows"
)

func openCorpusSource(root *os.Root, _ *os.File, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}
