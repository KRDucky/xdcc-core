// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// docker runs the Docker CLI on the default context and returns its
// trimmed output. Every container and network the harness creates is named
// with the session's prefix, so cleanup never touches anything else.
func docker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"--context", "default"}, args...)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	s := strings.TrimSpace(out.String())
	if err != nil {
		return s, fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, s)
	}
	return s, nil
}

func dockerExists(kind, name string) bool {
	_, err := docker(context.Background(), kind, "inspect", name)
	return err == nil
}

func imageID(tag string) string {
	id, err := docker(context.Background(), "image", "inspect", "--format", "{{.Id}}", tag)
	if err != nil {
		return ""
	}
	return id
}

// cleanup removes every container and network whose name starts with
// prefix. It never removes images.
func cleanup(prefix string) {
	ctx := context.Background()
	if out, err := docker(ctx, "ps", "-a", "--filter", "name="+prefix, "--format", "{{.Names}}"); err == nil {
		for _, n := range strings.Fields(out) {
			if strings.HasPrefix(n, prefix) {
				docker(ctx, "rm", "-f", n)
			}
		}
	}
	if out, err := docker(ctx, "network", "ls", "--filter", "name="+prefix, "--format", "{{.Name}}"); err == nil {
		for _, n := range strings.Fields(out) {
			if strings.HasPrefix(n, prefix) {
				docker(ctx, "network", "rm", n)
			}
		}
	}
}
