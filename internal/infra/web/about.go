package web

import (
	"net/http"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/carlmjohnson/versioninfo"

	"github.com/1995parham-me/farvardin/internal/infra/store"
)

// aboutCollection is one address book or calendar on the About page.
type aboutCollection struct {
	Kind    string
	Name    string
	Objects int
	Changed time.Time
}

// aboutField is one line of a list on the About page.
type aboutField struct {
	Label string
	Value string
	Copy  bool
}

// about shows what this server is: its build, its settings, its
// collections and the memory it uses.
func (h *Handler) about(w http.ResponseWriter, r *http.Request) {
	build := []aboutField{
		{Label: "Version", Value: versioninfo.Short(), Copy: false},
		{Label: "Go", Value: runtime.Version(), Copy: false},
		{Label: "Platform", Value: runtime.GOOS + "/" + runtime.GOARCH, Copy: false},
	}

	if versioninfo.Revision != "unknown" {
		build = append(build, aboutField{Label: "Commit", Value: versioninfo.Revision, Copy: true})
	}

	if !versioninfo.LastCommit.IsZero() {
		build = append(build, aboutField{Label: "Committed", Value: versioninfo.LastCommit.Local().Format("2 Jan 2006 15:04"), Copy: false}) //nolint:gosmopolitan // the owner's zone
	}

	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Path != "" {
		build = append(build, aboutField{Label: "Module", Value: bi.Main.Path, Copy: false})
	}

	base := requestBase(r)

	server := []aboutField{
		{Label: "Started", Value: h.started.Local().Format("2 Jan 2006 15:04") + " (" + ago(h.started) + ")", Copy: false}, //nolint:gosmopolitan // the owner's zone
		{Label: "Time zone", Value: time.Local.String(), Copy: false},                                                      //nolint:gosmopolitan // the owner's zone
		{Label: "DAV address", Value: base + h.davPrefix + "/", Copy: true},
		{Label: "Principal", Value: h.store.Principal(), Copy: false},
		{Label: "UI login", Value: onOff(h.sessions != nil, "its own (JWT)", "a proxy in front"), Copy: false},
		{Label: "WebDAV-Push", Value: onOff(h.push, "on", "off"), Copy: false},
		{Label: "MCP", Value: onOff(h.mcp, base+"/mcp", "off"), Copy: h.mcp},
	}

	if len(h.region) > 0 {
		server = append(server, aboutField{Label: "Phone regions", Value: strings.Join(h.region, ", "), Copy: false})
	}

	var cols []aboutCollection

	for _, k := range []struct {
		kind  store.Kind
		label string
	}{{store.AddressBook, "Address book"}, {store.Calendar, "Calendar"}} {
		for _, c := range h.store.Collections(k.kind) {
			ac := aboutCollection{Kind: k.label, Name: c.Name(), Objects: 0, Changed: time.Time{}}

			if snap, err := c.Snapshot(); err == nil {
				ac.Objects = len(snap.Objects)
			}

			if rev, err := c.Recent(1); err == nil && len(rev) > 0 {
				ac.Changed = rev[0].When
			}

			cols = append(cols, ac)
		}
	}

	var mem runtime.MemStats

	runtime.ReadMemStats(&mem)

	usage := []aboutField{
		{Label: "Heap in use", Value: mibString(mem.HeapInuse), Copy: false},
		{Label: "From the OS", Value: mibString(mem.Sys), Copy: false},
		{Label: "Goroutines", Value: strconv.Itoa(runtime.NumGoroutine()), Copy: false},
		{Label: "CPUs used", Value: strconv.Itoa(runtime.GOMAXPROCS(0)), Copy: false},
	}

	h.render(w, r, "about.html", map[string]any{
		"Title": "About", "Build": build, "Server": server, "Collections": cols, "Usage": usage,
	})
}

// requestBase is the scheme and host the browser used, so the addresses
// on the About page work from where the page was opened.
func requestBase(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}

	return scheme + "://" + r.Host
}

func onOff(on bool, yes, no string) string {
	if on {
		return yes
	}

	return no
}

// mibString shows a byte count in MiB with one decimal.
func mibString(n uint64) string {
	const mib = 1 << 20

	return strconv.FormatFloat(float64(n)/mib, 'f', 1, 64) + " MiB"
}
