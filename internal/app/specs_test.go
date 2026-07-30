package app

import (
	"reflect"
	"testing"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/workspace"
)

// --- buildSpecs: extensions deps fold into feature set ----------------------

// Regression: extension entries declare `deps.features` in their frontmatter
// (e.g., filesystem-mcp needs `node` for `npm install -g …`). Before the
// fix in buildSpecs, those declarations were documentation-only and the
// resolved feature list contained only the profile baseline — so the
// install snippet hit "npm: not found" at docker build time.
func TestBuildSpecs_ExtensionDepsAreFoldedIntoFeatures(t *testing.T) {
	// `backend` profile has no node; filesystem-mcp's deps.features = [node]
	// — so a successful merge means the resolved feature list includes node.
	pin := config.Pin{
		Harness:    "claude-code",
		Profile:    "backend",
		Extensions: []string{"filesystem-mcp"},
	}
	_, ws, err := buildSpecs(pin, Options{})
	if err != nil {
		t.Fatalf("buildSpecs: %v", err)
	}
	if !containsString(ws.Features, "node") {
		t.Errorf("expected resolved Features to include \"node\" via extensions dep, got %v", ws.Features)
	}
}

// --dind must NOT change the resolved feature set. The docker client is
// baked into every base image, so an image built with --dind is
// byte-identical to one built without it — that's what lets toggling
// --dind reuse the existing image instead of rebuilding from scratch.
func TestBuildSpecs_DinDDoesNotChangeFeatures(t *testing.T) {
	pin := config.Pin{
		Harness: "claude-code",
		Profile: "minimal", // minimal has no features — clean baseline
	}
	_, wsOff, err := buildSpecs(pin, Options{DinD: false})
	if err != nil {
		t.Fatalf("buildSpecs without DinD: %v", err)
	}
	_, wsOn, err := buildSpecs(pin, Options{DinD: true})
	if err != nil {
		t.Fatalf("buildSpecs with DinD: %v", err)
	}
	if !reflect.DeepEqual(wsOff.Features, wsOn.Features) {
		t.Errorf("--dind changed the feature set (would force a rebuild): off=%v on=%v",
			wsOff.Features, wsOn.Features)
	}
	// And the fingerprint (image identity) must be identical too.
	if workspace.Fingerprint(wsOff) != workspace.Fingerprint(wsOn) {
		t.Errorf("--dind changed the workspace fingerprint — image would rebuild")
	}
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
