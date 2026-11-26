# Keycloak with Matura's extension (token mapper, MFA policy and tenant SSO authenticators), built for production:
# "start --optimized" works as it is. Build context: repository root.
#   docker build -f keycloak/Dockerfile -t matura-keycloak .
FROM maven:3.9-eclipse-temurin-21 AS extension
WORKDIR /src
COPY keycloak/extensions/pom.xml .
RUN mvn -q -B dependency:go-offline
COPY keycloak/extensions/src ./src
RUN mvn -q -B package

# Keycloak's build step: these options are fixed in the image, so they are not repeated at run time
FROM quay.io/keycloak/keycloak:26.8.2 AS build
ENV KC_DB=postgres KC_HEALTH_ENABLED=true KC_METRICS_ENABLED=true
COPY --from=extension /src/target/matura-keycloak-*.jar /opt/keycloak/providers/
RUN /opt/keycloak/bin/kc.sh build

FROM quay.io/keycloak/keycloak:26.8.2
COPY --from=build /opt/keycloak/ /opt/keycloak/
COPY --chmod=0755 keycloak/matura-kc.sh /opt/keycloak/bin/matura-kc.sh
ENTRYPOINT ["/opt/keycloak/bin/matura-kc.sh"]
