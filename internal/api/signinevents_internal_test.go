// SPDX-License-Identifier: Apache-2.0

package api

import "time"

// SetSignInPostTime changes how long one post of sign-in events is worked on, until the function returned is called.
func SetSignInPostTime(d time.Duration) func() {
	was := signInPostTime
	signInPostTime = d
	return func() { signInPostTime = was }
}
