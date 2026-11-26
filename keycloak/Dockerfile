# SPDX-License-Identifier: Apache-2.0
# Keycloak with Matura's extension (token mapper, MFA policy and tenant SSO authenticators), built for production:
# "start --optimized" works as it is. Build context: repository root.
#   docker build -f keycloak/Dockerfile -t matura-keycloak .
FROM maven:3.9-eclipse-temurin-21@sha256:99e61abcff91a9b1333463bd8451fb18495d6eba9250ac66a338b518f8278320 AS extension
WORKDIR /src
COPY keycloak/extensions/pom.xml .
RUN mvn -q -B dependency:go-offline
COPY keycloak/extensions/src ./src
RUN mvn -q -B package

# Keycloak's build step: these options are fixed in the image, so they are not repeated at run time
FROM quay.io/keycloak/keycloak:26.8.2@sha256:7e66a96e4739239070aeaf72e4c5decf0f7f682cfc725b9f7ea2b336eaba38b3 AS build
ENV KC_DB=postgres KC_HEALTH_ENABLED=true KC_METRICS_ENABLED=true
COPY --from=extension /src/target/matura-keycloak-*.jar /opt/keycloak/providers/
RUN /opt/keycloak/bin/kc.sh build

FROM quay.io/keycloak/keycloak:26.8.2@sha256:7e66a96e4739239070aeaf72e4c5decf0f7f682cfc725b9f7ea2b336eaba38b3
COPY --from=build /opt/keycloak/ /opt/keycloak/
COPY --chmod=0755 keycloak/matura-kc.sh /opt/keycloak/bin/matura-kc.sh
ENTRYPOINT ["/opt/keycloak/bin/matura-kc.sh"]
