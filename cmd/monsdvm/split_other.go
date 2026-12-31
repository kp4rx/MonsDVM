//go:build !linux

package main

import "path/filepath"

func split(configPath string) parts { return whole(filepath.Dir(configPath)) }
