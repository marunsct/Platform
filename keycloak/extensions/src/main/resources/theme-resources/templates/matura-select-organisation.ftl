<#-- SPDX-License-Identifier: Apache-2.0 -->
<#-- The organisation chooser (technical specification §6). A plain form that works without JavaScript; the script only
     filters the list as the person types. Texts are theme messages (messages_en.properties). -->
<#import "template.ftl" as layout>
<@layout.registrationLayout displayMessage=false; section>
    <#if section = "header">
        ${msg("maturaChooseTitle")}
    <#elseif section = "form">
        <p id="matura-signed-in">${msg("maturaSignedInAs", maturaEmail)}</p>
        <#if maturaSearchable>
            <form id="matura-search" role="search" action="${url.loginAction}" method="post"
                  data-complete="${maturaComplete?c}" data-matches="${msg("maturaMatches", "{n}")}"
                  data-none="${msg("maturaNoMatches")}"
                  style="margin-bottom: 1rem;">
                <label for="matura-q" class="${properties.kcLabelClass!}">${msg("maturaSearchLabel")}</label>
                <div style="display: flex; gap: 0.5rem; flex-wrap: wrap;">
                    <input type="search" id="matura-q" name="q" value="${maturaQuery}" autocomplete="off"
                           maxlength="100" style="flex: 1 1 12rem; min-width: 0; padding: 0.4rem 0.5rem;">
                    <button type="submit" class="${properties.kcButtonClass!} ${properties.kcButtonSecondaryClass!}">${msg("maturaSearchButton")}</button>
                </div>
                <p id="matura-matches" role="status"><#if maturaChoices?size == 0>${msg("maturaNoMatches")}<#else>${msg("maturaMatches", maturaChoices?size?c)}</#if></p>
                <#if !maturaComplete && maturaQuery == "">
                    <p>${msg("maturaMore", maturaChoices?size?c)}</p>
                </#if>
            </form>
        </#if>
        <form id="matura-organisations" action="${url.loginAction}" method="post">
            <div role="group" aria-labelledby="kc-page-title">
                <ul style="list-style: none; margin: 0; padding: 0;">
                    <#list maturaChoices as org>
                        <li data-search="${org.name?lower_case} ${org.slug}" style="margin-bottom: 0.5rem;">
                            <#assign who><span>${org.name}</span> <span>&#8212; ${msg("maturaRole_" + org.tenant_role)}<#if org.kind == "personal">, ${msg("maturaPersonal")}</#if></span></#assign>
                            <#if org.selectable>
                                <button type="submit" name="tenant" value="${org.id}"
                                        class="${properties.kcButtonClass!} ${properties.kcButtonBlockClass!} <#if org.id == maturaPreselected>${properties.kcButtonPrimaryClass!}<#else>${properties.kcButtonSecondaryClass!}</#if>"
                                        style="width: 100%; white-space: normal;"<#if org.id == maturaPreselected> autofocus</#if>>${who}</button>
                            <#else>
                                <button type="button" disabled aria-describedby="matura-reason-${org.id}"
                                        class="${properties.kcButtonClass!} ${properties.kcButtonBlockClass!}"
                                        style="width: 100%; white-space: normal;">${who}</button>
                                <p id="matura-reason-${org.id}" style="margin: 0.25rem 0 0;">${msg("maturaReason_" + (org.reason)!"inactive")}</p>
                            </#if>
                        </li>
                    </#list>
                </ul>
            </div>
        </form>
        <p style="margin-top: 1.5rem;"><a id="matura-other-account" href="${url.loginRestartFlowUrl}">${msg("maturaOtherAccount")}</a></p>
        <#if maturaSearchable>
            <script src="${url.resourcesPath}/js/matura-organisations.js" defer></script>
        </#if>
    </#if>
</@layout.registrationLayout>
