//go:build windows

package telemetry

import "os"

func lockFile(*os.File) error { return nil }
func unlockFile(*os.File)     {}
