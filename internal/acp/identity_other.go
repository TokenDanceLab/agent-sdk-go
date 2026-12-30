//go:build !linux && !darwin && !windows

package acp

import "os"

func privateDirectory(os.FileInfo) bool    { return false }
func directoryID(*os.File) (string, error) { return "", errWorkspace }
