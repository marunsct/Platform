// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.Config;
import org.keycloak.models.UserModel;

/** The authenticators' SPI option {@code enrol-action}: the required action that enrols a second factor. */
final class EnrolOption {

    private EnrolOption() {}

    static String read(Config.Scope config) {
        String v = config.get("enrolAction");
        return v == null || v.isBlank() ? UserModel.RequiredAction.CONFIGURE_TOTP.name() : v;
    }
}
