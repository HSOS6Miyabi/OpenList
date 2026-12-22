//go:build !windows

package cmd

import "os"

func resolveExistingFinalPath(string) (string, error) {
	return "", os.ErrInvalid
}

func normalizeWindowsLocalAdminShare(path string) string { return path }

func normalizeWindowsFinalPath(path string) string { return path }

func normalizeWindowsUNCAuthority(path string) string { return path }
