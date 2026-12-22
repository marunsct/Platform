#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Fills keycloak/extensions/.maven-repo with every artifact the Keycloak image's Maven steps need, kept in the
# runner's ~/.m2/repository (restored from the Actions cache by actions/setup-java), so that keycloak/Dockerfile does
# not download them from Maven Central again. Central answers the shared GitHub runners with 429 Too Many Requests
# when they download too much, and Sonatype's advice is to cache rather than retry.
#
#   scripts/ci/keycloak-maven-repo.sh
#
# Run it before any build of keycloak/Dockerfile (docker build, buildx, Compose, deploy/test.sh --live). Without the
# directory the image downloads everything itself, as it does outside CI. The goals run in the Dockerfile's own Maven
# image: another Maven release would pick other default plugin versions.
set -euo pipefail
cd "$(dirname "$0")/../.."
image=$(awk '$1 == "FROM" && $NF == "extension" { for (i = 2; i <= NF; i++) if ($i ~ /^maven:/) print $i }' keycloak/Dockerfile)
[ -n "$image" ] || { echo "no Maven image found in keycloak/Dockerfile" >&2; exit 1; }
repo="$HOME/.m2/repository"   # the directory actions/setup-java caches
mkdir -p "$repo"
mvn() {
  docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e MAVEN_CONFIG=/tmp/.m2 -v "$repo:/repo" \
    -v "$PWD/keycloak/extensions:/src" -w /src "$image" mvn -q -B -ntp -Dmaven.repo.local=/repo "$@"
}
# the Dockerfile's goals: go-offline, then package with its tests (their runner is resolved only then)
mvn org.apache.maven.plugins:maven-dependency-plugin:3.11.0:go-offline
mvn package
rm -rf keycloak/extensions/target keycloak/extensions/.maven-repo
cp -a "$repo" keycloak/extensions/.maven-repo
du -sh keycloak/extensions/.maven-repo
