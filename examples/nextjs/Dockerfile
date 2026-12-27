# SPDX-License-Identifier: Apache-2.0
# The sample app on this checkout's SDKs. From the repository's root: docker build -f examples/nextjs/Dockerfile .
FROM node:26.15.1-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS build
ENV NEXT_TELEMETRY_DISABLED=1 STANDALONE=1
WORKDIR /src
COPY sdk/typescript sdk/typescript
COPY sdk/react sdk/react
RUN cd sdk/typescript && npm ci && cd ../react && npm ci
COPY examples/nextjs examples/nextjs
# .next/standalone is the server with the packages it needs; the app resizes no pictures, so sharp stays out
RUN cd examples/nextjs && npm ci && npm run build \
    && rm -rf .next/standalone/node_modules/sharp .next/standalone/node_modules/@img \
    && mv .next/static .next/standalone/.next/static

FROM node:26.15.1-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e
WORKDIR /app
COPY --from=build /src/examples/nextjs/.next/standalone ./
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 HOSTNAME=0.0.0.0 PORT=6013
USER 65532:65532
EXPOSE 6013
CMD ["node", "server.js"]
