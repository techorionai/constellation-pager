package openapi_test

import (
	"os"
	"strings"
	"testing"

	"github.com/techorionai/constellation-platform-go/eventtypes"
	"github.com/techorionai/constellation-platform-go/manifest"

	"github.com/techorionai/constellation-pager/api/openapi"
)

// U2: the embedded manifest and the embedded event type registration load with
// the checks of platform-go. The manifest has 5 permissions and 4 roles. The
// registration has 3 event types.
func TestU2_EmbeddedFiles(t *testing.T) {
	perms, err := manifest.Load(openapi.Files, openapi.PagerManifestPath)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	if perms.App != "pager" || len(perms.Permissions) != 5 || len(perms.DefaultRoles) != 4 {
		t.Fatalf("manifest = %+v", perms)
	}
	reg, err := eventtypes.Load(openapi.Files, openapi.PagerEventTypesPath)
	if err != nil {
		t.Fatalf("eventtypes.Load: %v", err)
	}
	if reg.App != "pager" || len(reg.EventTypes) != 3 {
		t.Fatalf("registration: app = %q, types = %v", reg.App, reg.Types())
	}
}

// The version file names the tag of the copied contract files.
func TestContractsVersion(t *testing.T) {
	raw, err := os.ReadFile("CONTRACTS_VERSION")
	if err != nil {
		t.Fatal(err)
	}
	v := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(v, "v") || strings.Count(v, ".") != 2 {
		t.Fatalf("CONTRACTS_VERSION = %q", v)
	}
}
