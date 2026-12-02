// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"encoding/json"

	"github.com/marunsct/Platform/internal/store"
)

// registeredHash reads a manifest file as maturad does (the stored form, with defaults filled and checked) and hashes
// the result as store.ManifestHash does. It answers "" for a file maturad would refuse: the kit's checks do not need a
// whole manifest, and a hash of something that is not what Matura stores would never match anyway.
func registeredHash(raw []byte) string {
	var sm store.Manifest
	if json.Unmarshal(raw, &sm) != nil || sm.Normalize() != nil {
		return ""
	}
	return store.ManifestHash(sm)
}
