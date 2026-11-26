// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"net/http"
	"testing"
)

func TestPostRefusesWhatCannotBeSent(t *testing.T) {
	for _, url := range []string{"://nonsense", "http://127.0.0.1:1/hook"} {
		if status, err := Post(context.Background(), http.DefaultClient, url, []byte("k"), "evt_1", []byte("{}")); err == nil || status != 0 {
			t.Errorf("%s: %d %v", url, status, err)
		}
	}
}
