// SPDX-License-Identifier: Apache-2.0

package placement

// OnOldServers lets a test provision on a server older than the oldest supported, as releases before this one did.
func OnOldServers(p *Postgres) { p.anyVersion = true }
