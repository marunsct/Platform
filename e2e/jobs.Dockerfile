# The sample FastAPI and Celery app of scripts/e2e.sh (e2e/fixtures/jobs_app.py) on this checkout's Python SDK.
#   docker build -f e2e/jobs.Dockerfile .
FROM python:3.12-slim@sha256:5e2bdb1b0d542d5039cffb8181c65930093949194a65c365dfb1b0fe13a4fa5b
COPY sdk/python /sdk
# the versions of the SDK's lock file
RUN pip install --no-cache-dir uv==0.13.5 \
    && uv export --project /sdk --frozen --no-dev --no-emit-project --no-hashes \
         --extra fastapi --extra celery --extra migrate --extra postgres > /tmp/requirements.txt \
    && uv pip install --system --no-cache -r /tmp/requirements.txt uvicorn==0.54.0 \
    && uv pip install --system --no-cache --no-deps /sdk
COPY e2e/fixtures/jobs_app.py /app/
WORKDIR /app
USER 65532:65532
