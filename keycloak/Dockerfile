# SPDX-License-Identifier: Apache-2.0
# Keycloak with Matura's extension (token mapper, MFA policy and tenant SSO authenticators), built for production:
# "start --optimized" works as it is. Build context: repository root.
#   docker build -f keycloak/Dockerfile -t matura-keycloak .
# The first two stages produce only Java bytecode, so they run on the builder's own platform: a multi-arch build then
# needs no emulation (the last stage only copies files).
FROM --platform=$BUILDPLATFORM maven:3.10.2-eclipse-temurin-27@sha256:f290c21ed5f807f94c4d9cb4bfd7d73fa2be3b3905ee508130352935eea0e23f AS extension
WORKDIR /src
COPY keycloak/extensions/pom.xml .
# In CI, keycloak/extensions/.maven-repo (scripts/ci/keycloak-maven-repo.sh) holds every artifact these steps need, from
# the runner's cache: Maven Central answers the shared GitHub runners with 429 Too Many Requests. Without it, Maven
# downloads them. The plugin is named in full, so Maven does not first fetch Central's plugin-prefix metadata.
RUN --mount=type=bind,source=keycloak/extensions,target=/ext \
    if [ -d /ext/.maven-repo ]; then mkdir -p /root/.m2 && cp -a /ext/.maven-repo /root/.m2/repository; fi && \
    mvn -q -B -ntp org.apache.maven.plugins:maven-dependency-plugin:3.11.0:go-offline
COPY keycloak/extensions/src ./src
RUN mvn -q -B -ntp package

# Keycloak's build step: these options are fixed in the image, so they are not repeated at run time
FROM --platform=$BUILDPLATFORM quay.io/keycloak/keycloak:26.8.4-2@sha256:d6fa62cdbf02f731d58ecc23d26dc90d3696a7bd839d6452189ad19b454bb165 AS build
# KC_EVENT_METRICS_USER_ENABLED counts sign-ins and their errors (keycloak_user_events_total), which the chart's
# alert MaturaSignInErrors reads
# cimd (client metadata documents, for outside MCP clients) does nothing in a realm without the client policy that
# keycloak/update_realm.py adds for --mcp-hosts; Matura's extension then keeps it out of the realm's metadata too
ENV KC_DB=postgres KC_HEALTH_ENABLED=true KC_METRICS_ENABLED=true KC_EVENT_METRICS_USER_ENABLED=true KC_FEATURES=cimd
COPY --from=extension /src/target/matura-keycloak-*.jar /opt/keycloak/providers/
RUN /opt/keycloak/bin/kc.sh build

FROM quay.io/keycloak/keycloak:26.8.4-2@sha256:d6fa62cdbf02f731d58ecc23d26dc90d3696a7bd839d6452189ad19b454bb165
COPY --from=build /opt/keycloak/ /opt/keycloak/
# the features the build above fixed, for start-dev, which builds again
ENV KC_FEATURES=cimd
COPY --chmod=0755 keycloak/matura-kc.sh /opt/keycloak/bin/matura-kc.sh
ENTRYPOINT ["/opt/keycloak/bin/matura-kc.sh"]
