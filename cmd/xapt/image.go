package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

var distroSuite = regexp.MustCompile(`^[a-z][a-z0-9-]+$`)

func defaultImage(snapshot, hostRoot string) string {
	const fallback = "debian:bookworm-slim"
	if snapshot != "" {
		return fallback
	}
	host, err := os.OpenRoot(hostRoot)
	if err != nil {
		return fallback
	}
	defer host.Close()
	id, suite := release(host)
	if !distroSuite.MatchString(suite) {
		return fallback
	}
	switch id {
	case "ubuntu":
		return "ubuntu:" + suite
	case "debian":
		return "debian:" + suite + "-slim"
	default:
		return fallback
	}
}

// Copy the image once, inside the engine's user namespace, preserving dpkg
// ownership, modes, hard links and symlinks. Runtime mounts belong to each run.
const copyImage = `
set -eo pipefail
cd /
tar --numeric-owner --one-file-system --xattrs \
    --exclude=./xapt-base --exclude=./dev --exclude=./proc --exclude=./sys \
    --exclude=./run --exclude=./tmp --exclude=./.dockerenv \
    --exclude=./etc/hosts --exclude=./etc/hostname --exclude=./etc/resolv.conf \
    -cpf - . | tar --numeric-owner --xattrs -xpf - -C /xapt-base
mkdir -p /xapt-base/{dev,proc,sys,run,tmp}
chmod 1777 /xapt-base/tmp
`

func seedImage(base, image string) (string, error) {
	if err := os.Mkdir(base, 0755); err != nil {
		return "", err
	}
	inspect := func() ([]byte, error) {
		return exec.Command("docker", "image", "inspect", "--format", "{{.Id}}", image).Output()
	}
	data, err := inspect()
	if err != nil {
		cmd := exec.Command("docker", "pull", image)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("fetch %s: %w", image, err)
		}
		data, err = inspect()
		if err != nil {
			return "", err
		}
	}
	id := strings.TrimSpace(string(data))
	cmd := exec.Command("docker", "run", "--rm", "--network=none", "--read-only",
		"--mount", bind(base, "/xapt-base", false), "--entrypoint", "/bin/bash", id, "-ec", copyImage)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("prepare base from %s: %w", image, err)
	}
	return id, nil
}
