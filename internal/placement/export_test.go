// SPDX-License-Identifier: Apache-2.0

package placement

import "github.com/jackc/pgx/v5"

// OnOldServers lets a test provision on a server older than the oldest supported, as releases before this one did.
func OnOldServers(p *Postgres) { p.anyVersion = true }

// Traced lets a test see what the driver sends to registered servers.
func Traced(p *Postgres, t pgx.QueryTracer) { p.tracer = t }
