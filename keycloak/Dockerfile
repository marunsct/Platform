# SPDX-License-Identifier: Apache-2.0
# Keycloak with Matura's extension (token mapper, MFA policy and tenant SSO authenticators), built for production:
# "start --optimized" works as it is. Build context: repository root.
#   docker build -f keycloak/Dockerfile -t matura-keycloak .
# The first two stages produce only Java bytecode, so they run on the builder's own platform: a multi-arch build then
# needs no emulation (the last stage only copies files).
FROM --platform=$BUILDPLATFORM maven:3.9-eclipse-temurin-21@sha256:99e61abcff91a9b1333463bd8451fb18495d6eba9250ac66a338b518f8278320 AS extension
WORKDIR /src
COPY keycloak/extensions/pom.xml .
# The plugin is named in full, so Maven does not first look its prefix up in Central's metadata, and the download is
# tried three times: a stalled connection to Maven Central has failed this step in CI now and then
# ("No plugin found for prefix 'dependency'" after 300 s), with nothing wrong in the build.
RUN for attempt in 1 2 3; do \
      mvn -q -B -ntp -Daether.connector.connectTimeout=20000 -Daether.connector.requestTimeout=60000 \
        org.apache.maven.plugins:maven-dependency-plugin:3.11.0:go-offline && exit 0; \
      echo "Maven Central download failed (attempt $attempt of 3)" >&2; sleep 10; \
    done; exit 1
COPY keycloak/extensions/src ./src
RUN mvn -q -B package

# Keycloak's build step: these options are fixed in the image, so they are not repeated at run time
FROM --platform=$BUILDPLATFORM quay.io/keycloak/keycloak:26.8.3@sha256:d4b6ba7b426d96b94d4b47d631d6eaa435c86a4857785491522aec92c51bc222 AS build
# KC_EVENT_METRICS_USER_ENABLED counts sign-ins and their errors (keycloak_user_events_total), which the chart's
# alert MaturaSignInErrors reads
ENV KC_DB=postgres KC_HEALTH_ENABLED=true KC_METRICS_ENABLED=true KC_EVENT_METRICS_USER_ENABLED=true
COPY --from=extension /src/target/matura-keycloak-*.jar /opt/keycloak/providers/
RUN /opt/keycloak/bin/kc.sh build

FROM quay.io/keycloak/keycloak:26.8.3@sha256:d4b6ba7b426d96b94d4b47d631d6eaa435c86a4857785491522aec92c51bc222
COPY --from=build /opt/keycloak/ /opt/keycloak/
COPY --chmod=0755 keycloak/matura-kc.sh /opt/keycloak/bin/matura-kc.sh
ENTRYPOINT ["/opt/keycloak/bin/matura-kc.sh"]
