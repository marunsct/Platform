// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

/** {@code /.well-known/oauth-authorization-server} (RFC 8414), before and after the realm's path. */
public final class MaturaOAuthMetadataFactory extends MaturaMetadataFactory {
    public MaturaOAuthMetadataFactory() { super("oauth-authorization-server"); }
    @Override public boolean isAvailableViaServerMetadata() { return true; }
}
