<#-- SPDX-License-Identifier: Apache-2.0 -->
<#import "template.ftl" as layout>
<@layout.registrationLayout displayMessage=false; section>
    <#if section = "header">
        ${msg("maturaChooseTitle")}
    <#elseif section = "form">
        <p id="matura-signed-in">${msg("maturaSignedInAs", maturaEmail)}</p>
        <form id="matura-organisations" action="${url.loginAction}" method="post">
            <ul class="matura-organisations" role="group" aria-labelledby="matura-signed-in"
                style="list-style: none; margin: 0; padding: 0;">
                <#list maturaChoices as org>
                    <#if org.selectable>
                        <li style="margin-bottom: 0.5rem;">
                            <button type="submit" name="tenant" value="${org.id}"
                                    class="${properties.kcButtonClass!} ${properties.kcButtonBlockClass!} <#if org.id == maturaPreselected>${properties.kcButtonPrimaryClass!}<#else>${properties.kcButtonSecondaryClass!}</#if>"
                                    style="width: 100%;"<#if org.id == maturaPreselected> autofocus</#if>>
                                <span>${org.name}</span>
                                <span>&#8212; ${msg("maturaRole_" + org.tenant_role)}<#if org.kind == "personal">, ${msg("maturaPersonal")}</#if></span>
                            </button>
                        </li>
                    </#if>
                </#list>
            </ul>
        </form>
    </#if>
</@layout.registrationLayout>
