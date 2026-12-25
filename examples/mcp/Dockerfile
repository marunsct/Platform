# SPDX-License-Identifier: Apache-2.0
# The sample MCP server on this checkout's Python SDK. From the repository's root: docker build -f examples/mcp/Dockerfile .
FROM python:3.12-slim@sha256:5e2bdb1b0d542d5039cffb8181c65930093949194a65c365dfb1b0fe13a4fa5b
COPY sdk/python /src/sdk/python
COPY examples/mcp/pyproject.toml examples/mcp/uv.lock examples/mcp/server.py examples/mcp/agent.py /src/examples/mcp/
WORKDIR /src/examples/mcp
# the versions of the lock file
RUN pip install --no-cache-dir uv==0.13.5 && uv sync --locked --no-dev --no-editable --no-cache
ENV PYTHONUNBUFFERED=1 PATH=/src/examples/mcp/.venv/bin:$PATH
USER 65532:65532
EXPOSE 6012
CMD ["uvicorn", "server:app", "--host", "0.0.0.0", "--port", "6012", "--log-level", "warning"]
