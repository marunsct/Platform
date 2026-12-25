# SPDX-License-Identifier: Apache-2.0
# The sample app on this checkout's TypeScript SDK. From the repository's root: docker build -f examples/express/Dockerfile .
FROM node:24.20.0-slim@sha256:ba849c60be29959425b8734d57b8b4b7d56f98edd9504c9af091d5281095a71e AS build
WORKDIR /src
COPY sdk/typescript sdk/typescript
RUN cd sdk/typescript && npm ci
COPY examples/express examples/express
RUN cd examples/express && npm ci

FROM node:24.20.0-slim@sha256:ba849c60be29959425b8734d57b8b4b7d56f98edd9504c9af091d5281095a71e
WORKDIR /app
COPY --from=build /src/examples/express/node_modules node_modules
COPY examples/express/package.json examples/express/*.js ./
ENV NODE_ENV=production HOST=0.0.0.0 PORT=6014
USER 65532:65532
EXPOSE 6014
CMD ["node", "server.js"]
