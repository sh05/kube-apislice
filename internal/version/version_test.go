package version

import (
	"runtime"
	"strings"
	"testing"
)

func TestGetAndString(t *testing.T) {
	info := Get()
	if info.Version == "" || info.Commit == "" || info.Date == "" {
		t.Fatalf("unexpected empty version metadata: %+v", info)
	}
	if info.GoVersion != runtime.Version() {
		t.Fatalf("expected GoVersion %q, got %q", runtime.Version(), info.GoVersion)
	}
	got := String()
	for _, needle := range []string{info.Version, "commit=" + info.Commit, "date=" + info.Date, "go=" + info.GoVersion} {
		if !strings.Contains(got, needle) {
			t.Fatalf("version String() %q missing %q", got, needle)
		}
	}
}
