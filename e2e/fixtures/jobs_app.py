# SPDX-License-Identifier: Apache-2.0
"""A small FastAPI and Celery app on the Python SDK, in the end-to-end suite (scripts/e2e.sh jobs): each organisation
asks for reports, a worker builds them in that organisation's data, and beat has them counted for every organisation.

    uvicorn jobs_app:app                   the web process
    celery -A jobs_app:jobs worker         the worker
    celery -A jobs_app:jobs beat           the scheduler (one only)
    python jobs_app.py                     migrate every organisation's storage (at each release)

Settings: MATURA_URL, MATURA_APP, MATURA_CLIENT_ID, MATURA_CLIENT_SECRET, MATURA_ISSUER, and MATURA_JWKS_URL when the
issuer's keys are reached at another address.
"""

# ruff: noqa: B008  (FastAPI dependencies are argument defaults)

import os
import sys
import uuid

from fastapi import Depends, FastAPI, HTTPException
from sqlalchemy import Connection, text
from sqlalchemy.orm import Session

from matura import Principal, SyncMaturaAPI, Verifier
from matura.celery import MaturaCelery
from matura.db import SyncTenantRouter
from matura.fastapi import MaturaFastAPI
from matura.migrate import MigrationTarget, Migrator

APP = os.environ["MATURA_APP"]
api = SyncMaturaAPI(os.environ["MATURA_URL"], APP, os.environ["MATURA_CLIENT_ID"], os.environ["MATURA_CLIENT_SECRET"])
tenants = SyncTenantRouter(api, max_age=5.0)  # seconds: short, for the test of suspension

# check_contract=False: this sample does not keep the matura_* tables. An app that does leaves it on, and the worker
# then also reads matura_tenant before a task.
jobs = MaturaCelery("jobs_app", api=api, broker="queue", results="queue", database=tenants, check_contract=False,
                    max_age=5.0)
jobs.conf.beat_schedule = {
    "count": {"task": "matura.for_each_tenant", "schedule": 3.0, "args": ["jobs_app.count_reports"]},
}


@jobs.task(name="jobs_app.build_report")
def build_report(title: str) -> None:
    with jobs.session() as db:  # no tenant in the statement: the session's scope fills it in
        db.execute(text("INSERT INTO report (title, built_by) VALUES (:title, :user)"),
                   {"title": title, "user": jobs.current().user_id})


@jobs.task(name="jobs_app.count_reports")
def count_reports() -> None:
    with jobs.session() as db:
        db.execute(text("INSERT INTO tally (reports) SELECT count(*) FROM report "
                        "ON CONFLICT (tenant_id) DO UPDATE SET reports = excluded.reports"))


matura = MaturaFastAPI(Verifier(issuer=os.environ["MATURA_ISSUER"], audience=APP,
                                jwks_url=os.environ.get("MATURA_JWKS_URL")), tenants=tenants)
app = FastAPI()
matura.install(app)


@app.post("/api/reports", status_code=202)
def request_report(body: dict, p: Principal = matura.require_permission("report.write"),
                   db: Session = Depends(matura.tenant_session)):
    # which tasks are the organisation's is the app's to remember: a task id alone says nothing about its tenant
    task_id = str(uuid.uuid4())
    db.execute(text("INSERT INTO job (task_id) VALUES (:id)"), {"id": task_id})
    with jobs.acting_for(p):
        build_report.apply_async((str(body.get("title", "")),), task_id=task_id, countdown=int(body.get("delay", 0)))
    return {"task": task_id}


@app.get("/api/reports/tasks/{task_id}")
def task_state(task_id: str, _: Principal = matura.require_permission("report.read"),
               db: Session = Depends(matura.tenant_session)):
    if db.execute(text("SELECT 1 FROM job WHERE task_id = :id"), {"id": task_id}).first() is None:
        raise HTTPException(404, "no such task")
    return {"state": jobs.AsyncResult(task_id).state}


@app.get("/api/reports")
def reports(_: Principal = matura.require_permission("report.read"),
            db: Session = Depends(matura.tenant_session)):
    titles = [r[0] for r in db.execute(text("SELECT title FROM report ORDER BY id"))]
    counted = db.execute(text("SELECT reports FROM tally")).scalar()
    return {"reports": titles, "counted": counted}


# every table: the tenant filled in from the session, and a forced policy on it (shared mode)
TABLES = {
    "report": "id bigserial PRIMARY KEY, tenant_id uuid NOT NULL DEFAULT {tenant}, title text NOT NULL, built_by text",
    "job": "task_id text PRIMARY KEY, tenant_id uuid NOT NULL DEFAULT {tenant}",
    "tally": "tenant_id uuid PRIMARY KEY DEFAULT {tenant}, reports bigint NOT NULL",
}
TENANT = "nullif(current_setting('matura.tenant_id', true), '')::uuid"


def upgrade(connection: Connection, _: MigrationTarget) -> None:
    for table, columns in TABLES.items():
        for statement in (
                f"CREATE TABLE IF NOT EXISTS {table} ({columns.format(tenant=TENANT)})",
                f"ALTER TABLE {table} ENABLE ROW LEVEL SECURITY",
                f"ALTER TABLE {table} FORCE ROW LEVEL SECURITY",
                f"DROP POLICY IF EXISTS tenant_isolation ON {table}",
                f"CREATE POLICY tenant_isolation ON {table} USING (tenant_id = {TENANT})"):
            connection.execute(text(statement))


if __name__ == "__main__":
    report = Migrator(api, upgrade).migrate_all()
    print(report.results)
    sys.exit(0 if report.ok and not report.with_status("skipped") else 1)
