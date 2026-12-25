<#-- SPDX-License-Identifier: Apache-2.0 -->
<#-- What an outside MCP client may do for the person (docs/guide/mcp-clients.md). Plain forms, without JavaScript. The
     program's name is its own word; the host its description comes from is what Keycloak checked, so it stands first. -->
<#import "template.ftl" as layout>
<#assign button = "${properties.kcButtonClass!} ${properties.kcButtonBlockClass!}">
<@layout.registrationLayout displayMessage=false; section>
    <#if section = "header">
        <#if outsideState == "ask">${msg("maturaOutsideTitle", outsideApp)}<#else>${msg("maturaOutsideNoTitle")}</#if>
    <#elseif section = "form">
        <p id="matura-outside-source" style="font-size: 1.15rem;"><strong>${outsideHost}</strong></p>
        <p>${msg("maturaOutsideWho", outsideName, outsideEmail)}</p>
        <#if outsideLoopback>
            <p id="matura-outside-loopback" role="note"><strong>${msg("maturaOutsideLoopback", outsideBack)}</strong></p>
        <#else>
            <p>${msg("maturaOutsideBack", outsideBack)}</p>
        </#if>
        <#if outsideState != "ask">
            <p id="matura-outside-refused" role="alert"><#if outsideState == "refused">${outsideReason?cap_first}.<#else>${msg("maturaOutsideUnavailable")}</#if></p>
            <form action="${url.loginAction}" method="post">
                <#if outsideState == "unavailable">
                    <button type="submit" name="decision" value="again" class="${button} ${properties.kcButtonPrimaryClass!}">${msg("maturaOutsideAgain")}</button>
                </#if>
                <button type="submit" name="decision" value="refuse" class="${button} ${properties.kcButtonSecondaryClass!}">${msg("maturaOutsideReturn")}</button>
            </form>
        <#elseif !(outsideOrganisation??)>
            <form action="${url.loginAction}" method="post">
                <fieldset style="border: 0; margin: 0; padding: 0;">
                    <legend>${msg("maturaOutsideWhich", outsideApp)}</legend>
                    <#list outsideOrganisations as org>
                        <button type="submit" name="organisation" value="${org.id}" class="${button} ${properties.kcButtonSecondaryClass!}"
                                style="white-space: normal; margin-top: 0.5rem;">${org.name}</button>
                    </#list>
                </fieldset>
                <button type="submit" name="decision" value="refuse" class="${button} ${properties.kcButtonSecondaryClass!}" style="margin-top: 1.5rem;">${msg("maturaOutsideRefuse")}</button>
            </form>
        <#else>
            <#if outsideWrong != ""><p id="matura-outside-wrong" role="alert">${outsideWrong?cap_first}.</p></#if>
            <form id="matura-outside" action="${url.loginAction}" method="post">
                <input type="hidden" name="organisation" value="${outsideOrganisation.id}">
                <p>${msg("maturaOutsideIn", outsideOrganisation.name)}</p>
                <fieldset style="border: 0; margin: 0 0 1rem; padding: 0;">
                    <legend>${msg("maturaOutsideWhat")}</legend>
                    <#list outsideOrganisation.permissions as p>
                        <div style="margin-top: 0.4rem;"><label>
                            <input type="checkbox" name="permission" value="${p.name}" checked>
                            <#if (p.description!"") != "">${p.description} <small>(${p.name})</small><#else>${p.name}</#if>
                        </label></div>
                    </#list>
                </fieldset>
                <fieldset style="border: 0; margin: 0 0 1rem; padding: 0;">
                    <legend>${msg("maturaOutsideLong")}</legend>
                    <#list outsideDays as d>
                        <label style="margin-right: 1rem;"><input type="radio" name="days" value="${d?c}"<#if d == 30> checked</#if>>
                            <#if d == 1>${msg("maturaOutsideDay")}<#else>${msg("maturaOutsideDays", d?c)}</#if></label>
                    </#list>
                </fieldset>
                <button type="submit" name="decision" value="allow" class="${button} ${properties.kcButtonPrimaryClass!}">${msg("maturaOutsideAllow")}</button>
                <button type="submit" name="decision" value="refuse" class="${button} ${properties.kcButtonSecondaryClass!}">${msg("maturaOutsideRefuse")}</button>
            </form>
            <p style="margin-top: 1rem;"><small>${msg("maturaOutsideEnd")}</small></p>
        </#if>
    </#if>
</@layout.registrationLayout>
