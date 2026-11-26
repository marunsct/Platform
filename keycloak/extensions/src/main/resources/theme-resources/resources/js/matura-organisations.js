// SPDX-License-Identifier: Apache-2.0
// The organisation chooser's search: filters the list as the person types. Without this script, or when the page does
// not hold the whole list (data-complete="false"), the search form is sent and the server filters.
const form = document.getElementById("matura-search");
if (form && form.dataset.complete === "true") {
    const input = document.getElementById("matura-q");
    const status = document.getElementById("matura-matches");
    const entries = [...document.querySelectorAll("#matura-organisations li[data-search]")];
    const filter = () => {
        const wanted = input.value.trim().toLowerCase();
        let shown = 0;
        for (const entry of entries) {
            const match = entry.dataset.search.includes(wanted);
            entry.hidden = !match;
            if (match) shown++;
        }
        status.textContent = shown ? form.dataset.matches.replace("{n}", String(shown)) : form.dataset.none;
    };
    input.addEventListener("input", filter);
    // Enter in the search field opens the only match; it never picks one of several by chance
    form.addEventListener("submit", (event) => {
        event.preventDefault();
        filter();
        const left = entries.filter((e) => !e.hidden).map((e) => e.querySelector("button[name=tenant]")).filter(Boolean);
        if (left.length === 1) left[0].focus();
    });
}
