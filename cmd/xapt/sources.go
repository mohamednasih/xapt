package main

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
)

// Optional host inputs may be unreadable, or may name a FIFO or device.
// Only regular files can supply configuration or keyring bytes.
func readConfigFile(root *os.Root, name string) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	return io.ReadAll(f)
}

func release(root *os.Root) (string, string) {
	data, err := readConfigFile(root, "etc/os-release")
	if err != nil {
		data, _ = readConfigFile(root, "usr/lib/os-release")
	}
	fields := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			fields[key] = strings.Trim(value, "\"'")
		}
	}
	return fields["ID"], fields["VERSION_CODENAME"]
}

func seedSources(stage string, base *os.Root, hostRoot string) error {
	upper := filepath.Join(stage, "upper")
	id, suite := release(base)
	if !distroSuite.MatchString(suite) {
		return fmt.Errorf("invalid snapshot distribution codename %q", suite)
	}
	var repo, security, components string
	switch id {
	case "debian":
		repo, security, components = "http://deb.debian.org/debian", "http://deb.debian.org/debian-security", "main"
	case "ubuntu":
		repo, security, components = "http://archive.ubuntu.com/ubuntu", "http://security.ubuntu.com/ubuntu", "main restricted universe multiverse"
		if runtime.GOARCH != "amd64" && runtime.GOARCH != "386" {
			repo = "http://ports.ubuntu.com/ubuntu-ports"
			security = repo
		}
	default:
		return fmt.Errorf("unsupported snapshot distribution %q", id)
	}
	key := "usr/share/keyrings/" + id + "-archive-keyring.gpg"
	data, err := readConfigFile(base, key)
	if err != nil {
		return fmt.Errorf("snapshot distribution key: %w", err)
	}
	if err := put(upper, key, data, 0644); err != nil {
		return err
	}
	// Hide the snapshot's original sources, including entries whose keys could not be imported.
	if err := syscall.Setxattr(filepath.Join(upper, "etc/apt"), "user.overlay.opaque", []byte("y"), 0); err != nil {
		return err
	}
	defaults := fmt.Sprintf("Types: deb\nURIs: %s\nSuites: %s %s-updates\nComponents: %s\nSigned-By: /%s\n\nTypes: deb\nURIs: %s\nSuites: %s-security\nComponents: %s\nSigned-By: /%s\n", repo, suite, suite, components, key, security, suite, components, key)
	dest := "etc/apt/sources.list.d/" + id + ".sources"
	if legacy, err := readConfigFile(base, "etc/apt/sources.list"); err == nil && regexp.MustCompile(`(?m)^\s*deb\s+`).Match(legacy) {
		// Use the image's layout so importing its sources replaces the defaults.
		// APT rejects duplicate URI/suite entries with conflicting Signed-By options.
		dest = "etc/apt/sources.list"
		defaults = fmt.Sprintf("deb [signed-by=/%s] %s %s %s\ndeb [signed-by=/%s] %s %s-updates %s\ndeb [signed-by=/%s] %s %s-security %s\n", key, repo, suite, components, key, repo, suite, components, key, security, suite, components)
	}
	if err := put(upper, dest, []byte(defaults), 0644); err != nil {
		return err
	}
	seenKeys := map[string][]byte{key: data}
	if err := importConfig(upper, base, base, seenKeys); err != nil {
		return err
	}
	host, err := os.OpenRoot(hostRoot)
	if err != nil {
		fmt.Fprintln(os.Stderr, "xapt: skipping host repository import:", err)
		return nil
	}
	defer host.Close()
	hostID, hostSuite := release(host)
	if hostID != "" && (hostID != id || (hostSuite != "" && hostSuite != suite)) {
		fmt.Fprintln(os.Stderr, "xapt: host and snapshot releases differ; using snapshot repositories")
		return nil
	}
	// Minimal images can lack a TLS trust bundle for imported HTTPS sources.
	const caBundle = "etc/ssl/certs/ca-certificates.crt"
	if _, err := base.Stat(caBundle); os.IsNotExist(err) {
		if pem, err := readConfigFile(host, caBundle); err == nil {
			if err := put(upper, caBundle, pem, 0644); err != nil {
				return err
			}
		}
	}
	return importConfig(upper, host, base, seenKeys)
}

func put(root, name string, data []byte, mode os.FileMode) error {
	dest := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	return os.WriteFile(dest, data, mode)
}

func names(root *os.Root, dir string) []string {
	d, err := root.Open(dir)
	if err != nil {
		return nil
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if !entry.IsDir() {
			out = append(out, dir+"/"+entry.Name())
		}
	}
	return out
}

var listKey = regexp.MustCompile(`(?i)\bsigned-by\s*=\s*([^\s\]]+)`)
var localURI = regexp.MustCompile(`(?i)\b(?:file|copy):[^[:space:]]+`)
var disabled = regexp.MustCompile(`(?im)^Enabled:[ \t]*no[ \t]*$`)

func signedBy(entry string) []string {
	var result []string
	for _, match := range listKey.FindAllStringSubmatch(entry, -1) {
		result = append(result, strings.Fields(strings.ReplaceAll(match[1], ",", " "))...)
	}
	active, embedded := false, false
	for _, line := range strings.Split(entry, "\n") {
		if len(line) == 0 || (line[0] != ' ' && line[0] != '\t') {
			key, val, _ := strings.Cut(line, ":")
			active = strings.EqualFold(key, "Signed-By")
			embedded = false
			if active {
				line = val
			}
		}
		if active {
			if strings.Contains(line, "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
				embedded = true
			}
			if !embedded {
				result = append(result, strings.Fields(line)...)
			}
		}
	}
	return result
}

func importConfig(upper string, source, base *os.Root, seenKeys map[string][]byte) error {
	configs := []string{"etc/apt/apt.conf", "etc/apt/preferences", "etc/apt/trusted.gpg", "etc/apt/auth.conf", "etc/dpkg/dpkg.cfg"}
	for _, dir := range []string{"etc/apt/apt.conf.d", "etc/apt/preferences.d", "etc/apt/trusted.gpg.d", "etc/apt/auth.conf.d", "etc/dpkg/dpkg.cfg.d"} {
		configs = append(configs, names(source, dir)...)
	}
	for _, rel := range configs {
		data, err := readConfigFile(source, rel)
		if err != nil {
			continue
		}
		mode := os.FileMode(0644)
		if strings.HasPrefix(rel, "etc/apt/auth.conf") {
			mode = 0600
		}
		if err := put(upper, rel, data, mode); err != nil {
			return err
		}
	}
	files := append([]string{"etc/apt/sources.list"}, names(source, "etc/apt/sources.list.d")...)
	for _, file := range files {
		ext := filepath.Ext(file)
		if ext != ".list" && ext != ".sources" {
			continue
		}
		data, err := readConfigFile(source, file)
		if err != nil {
			continue
		}
		separator := "\n"
		if ext == ".sources" {
			separator = "\n\n"
		}
		// A final newline is not part of a deb822 stanza. Split incoming
		// and saved entries identically so the last stanza compares equally.
		entries := func(data []byte) []string {
			content := strings.ReplaceAll(string(data), "\r\n", "\n")
			return strings.Split(strings.Trim(content, "\n"), separator)
		}
		var valid []string
		complete := true
		for _, entry := range entries(data) {
			if strings.TrimSpace(entry) == "" {
				continue
			}
			active := entry
			if ext == ".list" {
				// Validate only the active text, but retain the original comment.
				active, _, _ = strings.Cut(entry, "#")
			}
			if err := importEntry(active, upper, source, base, seenKeys); err != nil {
				if _, ok := err.(*skipSource); !ok {
					return err
				}
				fmt.Fprintf(os.Stderr, "xapt: skipping entry in %s: %v\n", file, err)
				complete = false
				continue
			}
			valid = append(valid, entry)
		}
		if !complete {
			if len(valid) == 0 {
				continue
			}
			// Keep previously working entries and retain the readable additions.
			prior, err := os.ReadFile(filepath.Join(upper, file))
			if err == nil {
				for _, saved := range entries(prior) {
					if saved != "" && !slices.Contains(valid, saved) {
						valid = append(valid, saved)
					}
				}
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		if err := put(upper, file, []byte(strings.Join(valid, separator)+"\n"), 0644); err != nil {
			return err
		}
	}
	return nil
}

type skipSource struct{ reason string }

func (e *skipSource) Error() string { return e.reason }

func importEntry(entry, upper string, source, base *os.Root, seenKeys map[string][]byte) error {
	var active []string
	for _, line := range strings.Split(entry, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			active = append(active, line)
		}
	}
	entry = strings.Join(active, "\n")
	if disabled.MatchString(entry) {
		return nil
	}
	for _, uri := range localURI.FindAllString(entry, -1) {
		u, err := url.Parse(uri)
		if err != nil || u.Host != "" || !filepath.IsAbs(u.Path) {
			return &skipSource{"unavailable local repository"}
		}
		if _, err := base.Stat(strings.TrimPrefix(filepath.Clean(u.Path), "/")); err != nil {
			return &skipSource{"local repository unavailable in the snapshot"}
		}
	}
	pending := map[string][]byte{}
	for _, path := range signedBy(entry) {
		if !strings.HasPrefix(path, "/") {
			continue
		}
		rel := strings.TrimPrefix(filepath.Clean(path), "/")
		data, err := readConfigFile(source, rel)
		if prior, ok := seenKeys[rel]; ok {
			if err == nil && !bytes.Equal(prior, data) {
				return &skipSource{"different saved key at " + path}
			}
			continue
		}
		if err != nil || len(bytes.TrimSpace(data)) == 0 {
			return &skipSource{"unreadable signing key " + path}
		}
		pending[rel] = data
	}
	for rel, data := range pending {
		if err := put(upper, rel, data, 0644); err != nil {
			return err
		}
		seenKeys[rel] = data
	}
	return nil
}
