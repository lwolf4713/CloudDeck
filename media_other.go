//go:build !windows

package main

import "os/exec"

func configureMediaCommand(cmd *exec.Cmd) {}
