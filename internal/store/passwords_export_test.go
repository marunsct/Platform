// SPDX-License-Identifier: Apache-2.0

package store

// PasswordQueries are the two queries NextPasswordJobElsewhere makes while passwords rotate.
func PasswordQueries() (own, shared string) { return nextOwnPassword(true), nextSharedPasswords(true) }
