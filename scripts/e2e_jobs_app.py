# SPDX-License-Identifier: Apache-2.0
"""The Celery application of scripts/e2e_sdk_jobs.py: what its worker, beat and publisher run. ``MATURA_JOBS_E2E``
names the app as that script registered it."""

from __future__ import annotations

import json
import os
import time
from pathlib import Path

from sqlalchemy import text

from matura import SyncMaturaAPI
from matura.celery import MaturaCelery
from matura.db import SyncTenantRouter

w = json.loads(os.environ["MATURA_JOBS_E2E"])
api = SyncMaturaAPI(w["url"], w["app"], w["client_id"], w["secret"])
router = SyncTenantRouter(api, max_age=2.0)
jobs = MaturaCelery("e2e_jobs_app", api=api, broker="queue", results="queue", database=router, max_age=2.0)
jobs.conf.update(
    broker_transport_options={"visibility_timeout": 5, "unacked_restore_interval": 1, "unacked_restore_throttle": 1},
    broker_connection_max_retries=None,
    beat_schedule={"report": {"task": "matura.for_each_tenant", "schedule": 2.0, "args": ["e2e_jobs_app.report"]}},
)


@jobs.task
def write_note(body: str) -> str:
    tid = jobs.current().tenant_id
    with jobs.session() as db:
        db.execute(text("INSERT INTO note (tenant_id, body) VALUES (:t, :b)"), {"t": tid, "b": body})
    return tid


@jobs.task
def read_notes() -> list[str]:
    with jobs.session() as db:  # no tenant in the query: the session alone decides what is seen
        return [r[0] for r in db.execute(text("SELECT body FROM note ORDER BY id"))]


@jobs.task
def who() -> str:
    return jobs.current().tenant_id


@jobs.task
def who_after(previous: str) -> list[str]:
    return [previous, jobs.current().tenant_id]


@jobs.task
def gather(results: list[str]) -> list[str]:
    return [jobs.current().tenant_id, *results]


@jobs.task
def spawn() -> str:
    return who.delay().id


@jobs.task(bind=True, max_retries=1)
def flaky(self) -> list:
    if self.request.retries == 0:
        raise self.retry(countdown=1)
    return [jobs.current().tenant_id, self.request.retries]


@jobs.task
def sleep(seconds: float) -> None:
    time.sleep(seconds)


@jobs.task(acks_late=True, reject_on_worker_lost=True)
def die_once(marker: str) -> str:
    if not Path(marker).exists():
        Path(marker).touch()
        os._exit(1)
    return jobs.current().tenant_id


@jobs.task(acks_late=True)
def held(marker: str) -> str:
    """Runs long the first time, so that its worker can be killed while it holds the unacknowledged message."""
    first = not Path(marker).exists()
    Path(marker).touch()
    time.sleep(60 if first else 0)
    return jobs.current().tenant_id


@jobs.task
def report() -> None:
    write_note("report")


@jobs.task(tenantless=True)
def nobody() -> str:
    return repr(jobs.current())
