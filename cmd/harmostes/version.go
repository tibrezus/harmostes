package main

import (
	"github.com/tibrezus/harmostes/version"
)

// Build metadata (ldflags-injected by GoReleaser, same as the other cmds).
var (
	versionValue  = version.Version
	versionCommit = version.GitCommit
	versionTime   = version.BuildTime
)
