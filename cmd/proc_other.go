//go:build !unix

package cmd

import "os/exec"

func ownProcessGroup(*exec.Cmd) {}
