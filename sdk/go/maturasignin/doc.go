// SPDX-License-Identifier: Apache-2.0

// Package maturasignin signs people in to a net/http app with Matura (contract §13,
// docs/spec/03-app-integration-contract.md): the app's backend holds the tokens, the browser a cookie it cannot read.
//
//	kit, err := maturasignin.FromEnv()
//	mux.Handle(kit.Prefix()+"/", kit.Handler())                       // /auth/sign-in, /auth/callback, /auth/me, …
//	mux.Handle("GET /notes", kit.Require(http.HandlerFunc(notes)))    // SessionFrom(r.Context()) in notes
//
// Without a Store the session is in the cookie, sealed, and the app runs as one process or behind sticky sessions. It
// uses the standard library only.
package maturasignin
