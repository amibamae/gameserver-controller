//go:build !windows

package main

import "testing"

func protectTestManagementKey(t *testing.T, _ string) {
	t.Helper()
}
