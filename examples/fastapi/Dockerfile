# SPDX-License-Identifier: Apache-2.0
# The sample app on this checkout's Python SDK. From the repository's root: docker build -f examples/fastapi/Dockerfile .
FROM python:3.15-slim@sha256:0f67aa500f18586fe4e9bb124c4431661e28e5254fddab76027fc8b8fc751b8a
COPY sdk/python /sdk
# the versions of the SDK's lock file
RUN pip install --no-cache-dir uv==0.13.5 \
    && uv export --project /sdk --frozen --no-dev --no-emit-project --no-hashes --extra fastapi > /tmp/requirements.txt \
    && uv pip install --system --no-cache -r /tmp/requirements.txt uvicorn==0.54.0 \
    && uv pip install --system --no-cache --no-deps /sdk
COPY examples/fastapi/app.py /app/
WORKDIR /app
ENV PYTHONUNBUFFERED=1
USER 65532:65532
EXPOSE 6010
CMD ["uvicorn", "app:app", "--host", "0.0.0.0", "--port", "6010", "--log-level", "warning"]
