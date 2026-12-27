//go:build stage1

package main

import "context"

// Stage 1 acts only on the request markers. A broken definition cannot stop an OS boot.
func bootSettingsForRequest(context.Context, reader, string, string, bootRequest) (bootSettings, error) {
	return bootSettings{}, nil
}
