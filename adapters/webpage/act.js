// The one function a look runs in a page: it finds what a step names and says where it is. It returns plain data.
(op, target, value) => {
  const norm = (s) => String(s ?? "").replace(/\s+/g, " ").trim().toLowerCase();
  const all = [];
  const walk = (root) => {
    for (const e of root.querySelectorAll("*")) {
      all.push(e);
      if (e.shadowRoot) walk(e.shadowRoot);
    }
  };
  walk(document);
  const seen = (e) => {
    const r = e.getBoundingClientRect();
    return r.width > 0 && r.height > 0 && getComputedStyle(e).visibility === "visible";
  };
  const button = (e) => e.matches("input[type=button],input[type=submit],input[type=reset]");
  const field = (e) => (e.matches("input,select,textarea") && !button(e)) || e.isContentEditable;
  const control = (e) => e.matches("a,button,input,select,textarea,summary,[role],[onclick],[tabindex]") || e.isContentEditable;
  const names = (e) => {
    const out = ["aria-label", "placeholder", "title", "alt"].map((a) => e.getAttribute(a));
    if (button(e)) out.push(e.value);
    for (const l of e.labels || []) out.push(l.textContent);
    for (const id of (e.getAttribute("aria-labelledby") || "").split(/\s+/)) if (id) out.push(document.getElementById(id)?.textContent);
    if (field(e)) out.push(e.getAttribute("name"));
    return out.map(norm).filter(Boolean);
  };
  const find = (fields) => {
    const css = target.startsWith("css=") ? target.slice(4) : /^[#.[]/.test(target) ? target : "";
    if (css) {
      try {
        return all.filter((e) => e.matches(css) && seen(e));
      } catch {
        if (target.startsWith("css=")) return null;
      }
    }
    const want = norm(target);
    const found = [];
    for (const e of all) {
      if (fields && !field(e)) continue;
      const own = names(e);
      const text = !field(e) && norm(e.textContent).includes(want) && seen(e) ? norm(e.innerText) : "";
      const exact = own.includes(want) || text === want;
      if ((!exact && !own.some((n) => n.includes(want)) && !text.includes(want)) || !seen(e)) continue;
      found.push({ e, rank: (exact ? 0 : 2) + (control(e) ? 0 : 1), size: text.length });
    }
    // The nearest name first, a control before plain text, the smallest text before what surrounds it.
    return found.sort((a, b) => a.rank - b.rank || a.size - b.size).map((f) => f.e);
  };
  const textOf = (e) => (e.matches("select") ? e.selectedOptions[0]?.text || "" : "value" in e && e.matches("input,textarea") ? e.value : e.innerText || "");
  const say = (e) => (e.tagName.toLowerCase() + " " + (names(e)[0] || norm(textOf(e)))).slice(0, 80).trim();
  const place = (e) => {
    e.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
    const r = e.getClientRects()[0] || e.getBoundingClientRect();
    const x = Math.min(Math.max(r.left + r.width / 2, 0), innerWidth - 1);
    const y = Math.min(Math.max(r.top + r.height / 2, 0), innerHeight - 1);
    let top = document.elementFromPoint(x, y);
    while (top?.shadowRoot?.elementFromPoint(x, y) && top.shadowRoot.elementFromPoint(x, y) !== top) top = top.shadowRoot.elementFromPoint(x, y);
    const near = !top || top === e || e.contains(top) || top.contains(e) || [...(e.labels || [])].some((l) => l.contains(top)) || e.getRootNode().host?.contains(top);
    return near ? { found: true, x, y } : { found: true, covered: say(top) };
  };

  const list = find(op === "fill");
  if (!list) return { bad: true };
  if (op === "find") {
    const want = norm(value);
    return { found: list.length > 0, holds: list.some((e) => norm(textOf(e)).includes(want) || norm(e.innerText).includes(want)), text: list.length ? norm(textOf(list[0])).slice(0, 120) : "" };
  }
  const e = list[0];
  if (!e) return { found: false };
  if (e.disabled || e.getAttribute("aria-disabled") === "true") return { found: true, disabled: true };
  if (op === "click") return place(e);
  if (op === "focus") {
    e.focus();
    return { found: true };
  }
  // fill
  const told = () => {
    e.dispatchEvent(new Event("input", { bubbles: true }));
    e.dispatchEvent(new Event("change", { bubbles: true }));
  };
  if (e.matches("select")) {
    const o = [...e.options].find((o) => norm(o.text) === norm(value) || o.value === value);
    if (!o) return { found: true, wrong: "в списке нет такого значения; есть: " + [...e.options].map((o) => o.text.trim()).join(", ").slice(0, 200) };
    e.value = o.value;
    told();
    return { found: true, done: true };
  }
  if (e.matches("input[type=checkbox],input[type=radio]")) return e.checked === (norm(value) === "true") ? { found: true, done: true } : place(e);
  if (e.matches("input[type=file]")) return { found: true, wrong: "файлы странице не передаются" };
  if (e.readOnly) return { found: true, wrong: "поле только для чтения" };
  if (e.matches("input[type=date],input[type=time],input[type=month],input[type=week],input[type=datetime-local],input[type=color],input[type=range]")) {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(e, value);
    if (e.value !== value) return { found: true, wrong: "поле не приняло значение: нужен вид, который использует браузер, например 2026-12-31" };
    told();
    return { found: true, done: true };
  }
  e.focus();
  if (e.select) e.select();
  else getSelection().selectAllChildren(e);
  return { found: true, typing: true };
}
