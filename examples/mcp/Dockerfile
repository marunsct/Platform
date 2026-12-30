# SPDX-License-Identifier: Apache-2.0
# The sample MCP server on this checkout's Python SDK. From the repository's root: docker build -f examples/mcp/Dockerfile .
FROM python:3.15-slim@sha256:0f67aa500f18586fe4e9bb124c4431661e28e5254fddab76027fc8b8fc751b8a
COPY sdk/python /src/sdk/python
COPY examples/mcp/pyproject.toml examples/mcp/uv.lock examples/mcp/server.py examples/mcp/agent.py /src/examples/mcp/
WORKDIR /src/examples/mcp
# the versions of the lock file
RUN pip install --no-cache-dir uv==0.13.5 && uv sync --locked --no-dev --no-editable --no-cache
ENV PYTHONUNBUFFERED=1 PATH=/src/examples/mcp/.venv/bin:$PATH
USER 65532:65532
EXPOSE 6012
CMD ["uvicorn", "server:app", "--host", "0.0.0.0", "--port", "6012", "--log-level", "warning"]
