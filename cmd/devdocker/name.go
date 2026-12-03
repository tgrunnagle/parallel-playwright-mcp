package main

import (
	"fmt"
	"hash/crc32"
	"path"
	"strings"
)

// imageRepo is the repository every deployment's image is tagged in.
const imageRepo = "playwright-mcp"

// Labels on a deployment's container. They are the only registry of
// deployments: down and gc find containers by them.
const (
	labelPrefix = "io.github.tgrunnagle.parallel-playwright-mcp."
	// LabelCheckout holds the checkout's absolute root path.
	LabelCheckout = labelPrefix + "checkout"
	// LabelOS holds the GOOS of the devdocker that created the container.
	LabelOS = labelPrefix + "os"
	// LabelCreated holds the creation time in Unix seconds.
	LabelCreated = labelPrefix + "created"
)

// maxDirLen caps the checkout part of a deployment name.
const maxDirLen = 20

// DeploymentName returns the container name for the checkout at root, as seen
// on goos: playwright-mcp-<dir>-<crc>. <dir> is the checkout's base name,
// lowercased, with each run of characters outside a-z0-9 replaced by one "-",
// trimmed of "-", cut to 20 characters, and trimmed again. <crc> is the
// CRC-32 (IEEE) of the cleaned path, lowercased on Windows, as 8 hex digits.
// A base name with nothing left after cleaning gives playwright-mcp-<crc>.
func DeploymentName(root, goos string) string {
	clean := cleanPath(root, goos)
	crc := crc32.ChecksumIEEE([]byte(pathKey(root, goos)))
	if dir := sanitizeDir(baseName(clean, goos)); dir != "" {
		return fmt.Sprintf("%s-%s-%08x", imageRepo, dir, crc)
	}
	return fmt.Sprintf("%s-%08x", imageRepo, crc)
}

// ImageTag returns the image tag of the deployment named name.
func ImageTag(name string) string {
	return imageRepo + ":" + name
}

// sanitizeDir turns a checkout's base name into the <dir> part of a
// deployment name.
func sanitizeDir(base string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
			continue
		}
		if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	dir := strings.Trim(b.String(), "-")
	if len(dir) > maxDirLen {
		dir = dir[:maxDirLen]
	}
	return strings.Trim(dir, "-")
}

// cleanPath returns p cleaned in goos's form: on Windows with backslash
// separators, repeated and trailing separators removed, and a UNC prefix
// kept; elsewhere as path.Clean leaves it. The case is kept.
func cleanPath(p, goos string) string {
	if goos != "windows" {
		return path.Clean(p)
	}
	s := strings.ReplaceAll(p, `\`, "/")
	unc := strings.HasPrefix(s, "//")
	s = path.Clean(s)
	if unc {
		s = "/" + s
	}
	if len(s) == 2 && s[1] == ':' {
		s += "/"
	}
	return strings.ReplaceAll(s, "/", `\`)
}

// pathKey returns the form of p that identifies a checkout on goos: cleaned,
// and lowercased on Windows, where paths are case-insensitive.
func pathKey(p, goos string) string {
	clean := cleanPath(p, goos)
	if goos == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

// samePath reports whether a and b name the same checkout on goos.
func samePath(a, b, goos string) bool {
	return pathKey(a, goos) == pathKey(b, goos)
}

// baseName returns the last element of the cleaned path p.
func baseName(p, goos string) string {
	sep := "/"
	if goos == "windows" {
		sep = `\`
	}
	return p[strings.LastIndex(p, sep)+1:]
}

// isAbsFor reports whether p is an absolute path in goos's form: a drive
// letter path or a UNC path on Windows, a path starting with "/" elsewhere.
func isAbsFor(p, goos string) bool {
	if goos != "windows" {
		return strings.HasPrefix(p, "/")
	}
	if strings.HasPrefix(p, `\\`) {
		return true
	}
	if len(p) < 3 || p[1] != ':' || (p[2] != '\\' && p[2] != '/') {
		return false
	}
	c := p[0] | 0x20
	return c >= 'a' && c <= 'z'
}
