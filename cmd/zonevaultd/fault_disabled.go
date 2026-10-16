//go:build !zvfault

package main

import (
	"zonevault/internal/config"
	"zonevault/internal/devices"
)

func configureFault(*config.Config) error { return nil }
func startFault(*devices.Service)         {}
