//go:build !unix && !windows

package securepath

import (
	"fmt"
	"os"
)

func ResolveDirectory(string) (string, os.FileInfo, error) {
	return "", nil, fmt.Errorf("statistics file storage requires Unix file ownership checks")
}

func ValidateDirectory(string, os.FileInfo) error {
	return fmt.Errorf("statistics file storage requires filesystem access controls")
}

func ValidateFile(*os.File, os.FileInfo) error {
	return fmt.Errorf("statistics file storage requires filesystem access controls")
}
