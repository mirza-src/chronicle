// Package scan checks a draft for things that must not reach the public
// blog: secrets, private addresses and hostnames, and names tied to private
// work.
package scan

import (
	"net/netip"
	"regexp"
	"sort"
	"strings"
)

type Hit struct {
	Kind  string // secret | ip | host | email | private-name
	Value string
	Line  int
}

// Placeholder returns a neutral stand-in for a hit.
func (h Hit) Placeholder() string {
	switch h.Kind {
	case "secret":
		return "<secret>"
	case "ip":
		return "<ip>"
	case "host":
		return "<host>"
	case "email":
		return "<email>"
	default:
		return "<name>"
	}
}

var secretRes = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{40,}\b`),
	regexp.MustCompile(`\bsk-(ant-)?[A-Za-z0-9_-]{20,}\b`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`),
	regexp.MustCompile(`\btskey-[A-Za-z0-9-]{20,}\b`),
	regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key)\s*[:=]\s*["']?[^\s"'<>]{8,}`),
}

var (
	ipRe    = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	emailRe = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)
	// Hosts that are private by construction.
	privHostRe = regexp.MustCompile(`(?i)\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.(?:ts\.net|internal|local|lan|home\.arpa|corp)\b`)
)

// Scan returns hits in text. privateNames are words tied to private work
// (organisation and repository names); allowed values are never reported.
func Scan(text string, privateNames []string, allowed map[string]bool) []Hit {
	var hits []Hit
	seen := map[string]bool{}
	add := func(kind, v string, line int) {
		if allowed[v] || seen[kind+v] {
			return
		}
		seen[kind+v] = true
		hits = append(hits, Hit{kind, v, line})
	}
	names := make([]*regexp.Regexp, 0, len(privateNames))
	for _, n := range privateNames {
		if len(n) >= 3 {
			names = append(names, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(n)+`\b`))
		}
	}
	for i, line := range strings.Split(text, "\n") {
		ln := i + 1
		for _, re := range secretRes {
			for _, m := range re.FindAllString(line, -1) {
				add("secret", m, ln)
			}
		}
		for _, m := range ipRe.FindAllString(line, -1) {
			if reportableIP(m) {
				add("ip", m, ln)
			}
		}
		for _, m := range privHostRe.FindAllString(line, -1) {
			add("host", m, ln)
		}
		for _, m := range emailRe.FindAllString(line, -1) {
			if !strings.HasSuffix(strings.ToLower(m), "@example.com") && !strings.Contains(m, "noreply") {
				add("email", m, ln)
			}
		}
		for _, re := range names {
			for _, m := range re.FindAllString(line, -1) {
				add("private-name", m, ln)
			}
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Line < hits[j].Line })
	return hits
}

// reportableIP: loopback, unspecified, documentation and version-like
// strings are fine; everything else (private LAN, tailnet, public) is
// reported.
func reportableIP(s string) bool {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return false // e.g. a version number like 1.2.3.400
	}
	if a.IsLoopback() || a.IsUnspecified() {
		return false
	}
	for _, p := range []string{"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "255.255.255.0/24"} {
		if netip.MustParsePrefix(p).Contains(a) {
			return false
		}
	}
	return true
}

// Apply replaces each value with its replacement in text.
func Apply(text string, repl map[string]string) string {
	// Longest first so a value inside another is not replaced early.
	keys := make([]string, 0, len(repl))
	for k := range repl {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, k := range keys {
		text = strings.ReplaceAll(text, k, repl[k])
	}
	return text
}
