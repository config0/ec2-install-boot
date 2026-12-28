//go:build stage1

package main

import "context"

// Stage 1 verifies membership and the request without loading settings. A broken definition cannot stop an OS boot.
func bootSettingsForRequest(context.Context, reader, string, string, bootRequest) (bootSettings, error) {
	return bootSettings{}, nil
}
