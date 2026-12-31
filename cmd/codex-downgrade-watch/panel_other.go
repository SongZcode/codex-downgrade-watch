//go:build !windows || (!amd64 && !386 && !arm64)

package main

import "errors"

func launchPanel(home string) bool { return false }
func servePanel(addr string) error { return errors.New("native panel is not available") }
