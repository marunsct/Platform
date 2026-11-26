// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.Config;
import org.keycloak.authentication.RequiredActionFactory;
import org.keycloak.authentication.RequiredActionProvider;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.KeycloakSessionFactory;

/** Registers {@link MaturaOrganisationChooser} as the required action {@code matura-select-organisation}. */
public class MaturaOrganisationChooserFactory implements RequiredActionFactory {

    @Override public String getId() { return MaturaOrganisationChooser.ID; }
    @Override public String getDisplayText() { return "Matura: choose an organisation"; }
    @Override public RequiredActionProvider create(KeycloakSession session) { return new MaturaOrganisationChooser(); }
    @Override public void init(Config.Scope config) {}
    @Override public void postInit(KeycloakSessionFactory factory) {}
    @Override public void close() {}
}
