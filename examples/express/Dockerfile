# SPDX-License-Identifier: Apache-2.0
# The sample app on this checkout's TypeScript SDK. From the repository's root: docker build -f examples/express/Dockerfile .
FROM node:26.15.1-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS build
WORKDIR /src
COPY sdk/typescript sdk/typescript
RUN cd sdk/typescript && npm ci
COPY examples/express examples/express
RUN cd examples/express && npm ci

FROM node:26.15.1-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e
WORKDIR /app
COPY --from=build /src/examples/express/node_modules node_modules
COPY examples/express/package.json examples/express/*.js ./
ENV NODE_ENV=production HOST=0.0.0.0 PORT=6014
USER 65532:65532
EXPOSE 6014
CMD ["node", "server.js"]
