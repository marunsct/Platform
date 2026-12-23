// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// Hash names a normalised map: "sha256:" and the SHA-256 of the map as json.Marshal writes it (ADR 0012 §3.8).
// Reports, approvals and evidence name a map by it. The order of tables and shared entries does not change it,
// because Normalize sorts them.
func (m Map) Hash() string {
	b, err := json.Marshal(m)
	if err != nil { // a Map holds only strings, numbers, booleans, slices and maps of them
		panic(err)
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Hashes are the hashes of every service's map, by service name.
func (d *Data) Hashes() map[string]string {
	if d == nil {
		return nil
	}
	out := make(map[string]string, len(d.Services))
	for name, m := range d.Services {
		if m != nil {
			out[name] = m.Hash()
		}
	}
	return out
}
