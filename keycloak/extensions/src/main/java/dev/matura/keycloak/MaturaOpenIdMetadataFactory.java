// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

/** {@code /.well-known/openid-configuration}: see {@link MaturaMetadataFactory}. */
public final class MaturaOpenIdMetadataFactory extends MaturaMetadataFactory {
    public MaturaOpenIdMetadataFactory() { super("openid-configuration"); }
}
