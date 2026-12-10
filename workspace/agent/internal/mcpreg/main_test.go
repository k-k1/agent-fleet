package mcpreg

import (
	"os"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/browserx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
)

// In a Workspace on ECS the Agent sets AWS_EC2_METADATA_DISABLED for everything it starts,
// this test binary included, and every stdio definition then forwards it. Start from a
// machine without it so the expected shapes do not depend on where the suite runs; the
// tests about that variable set it themselves.
func TestMain(m *testing.M) {
	os.Exit(testguard.Run(m, func() {
		os.Unsetenv("AWS_EC2_METADATA_DISABLED")
		// A workspace that runs these tests may itself carry AF_CP_INTERNAL_URL, which would send
		// the tests' requests past their fake CP (cpurl.Request).
		os.Unsetenv("AF_CP_INTERNAL_URL")
		// A kubernetes workspace sets it, and the af run-args would then carry
		// BrowserUnavailableFlag in every test that pins them.
		os.Unsetenv(browserx.UnavailableEnv)
		// Every fake server listens on 127.0.0.1, which the catalog's address rule refuses;
		// TestCatalogNetRefusesLocalAddresses turns the rule back on.
		catalogAllowLocal = true
	}))
}
