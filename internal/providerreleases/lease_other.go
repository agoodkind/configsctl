//go:build !unix

package providerreleases

import "errors"

func leaseProviderWorkspace(string) (func(), error) {
	return nil, errors.New("tofu.provider_releases requires Unix workspace locking")
}
