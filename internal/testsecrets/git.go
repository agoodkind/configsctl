package testsecrets

import (
	"os"
	"testing"
)

// GitIdentity selects the identity for local fixture commits.
//
// Tests retain synthetic identities unless both local override variables exist.
//
// Example:
//
//	name, email := GitIdentity(t, "Test", "test@example.invalid")
//	fmt.Println(name, email) // Test test@example.invalid
func GitIdentity(t *testing.T, name, email string) (string, string) {
	t.Helper()
	configuredName := os.Getenv("CONFIGSCTL_TEST_GIT_NAME")
	configuredEmail := os.Getenv("CONFIGSCTL_TEST_GIT_EMAIL")
	if configuredName == "" && configuredEmail == "" {
		return name, email
	}

	if configuredName == "" || configuredEmail == "" {
		t.Fatal("set both CONFIGSCTL_TEST_GIT_NAME and CONFIGSCTL_TEST_GIT_EMAIL")
	}

	return configuredName, configuredEmail
}
