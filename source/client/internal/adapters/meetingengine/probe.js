// One query or action on the meeting page, its same-site frames included. Rules are {s: CSS selector, t: regular
// expression}: with s, an element that is shown (and whose text, label, title or value matches t); with t alone, the text of
// the page without the containers of the chat, so that what somebody writes does not change the state of the bot.
(function (op, arg) {
  'use strict';
  const shown = (el) => {
    if (!el.getClientRects().length) return false;
    const style = el.ownerDocument.defaultView.getComputedStyle(el);
    return style.visibility !== 'hidden' && style.display !== 'none';
  };
  const docs = [document];
  for (let i = 0; i < docs.length && docs.length < 8; i++) {
    for (const frame of docs[i].querySelectorAll('iframe')) {
      try { if (frame.contentDocument && shown(frame)) docs.push(frame.contentDocument); } catch (error) { /* another site */ }
    }
  }
  const all = (selector) => docs.flatMap((d) => [...d.querySelectorAll(selector)]);
  const labels = (el) => [el.innerText, el.getAttribute('aria-label'), el.getAttribute('title'), el.value]
    .filter((v) => typeof v === 'string').map((v) => v.replace(/[’‘]/g, "'").replace(/\s+/g, ' ').trim()).filter(Boolean);
  const find = (rule, usable) => {
    const pattern = rule.t ? new RegExp(rule.t, 'i') : null;
    for (const el of all(rule.s)) {
      if (!shown(el) || (usable && (el.disabled || el.getAttribute('aria-disabled') === 'true' || el.classList.contains('disabled')))) continue;
      if (!pattern || labels(el).some((v) => pattern.test(v))) return el;
    }
    return null;
  };
  const first = (rules, usable) => {
    for (const rule of rules || []) {
      const el = find(rule, usable);
      if (el) return el;
    }
    return null;
  };
  const textOf = (el, selector) => {
    const found = selector && el.querySelector(selector);
    return found ? (found.innerText || found.textContent || '').trim() : '';
  };
  switch (op) {
    case 'state': {
      let text = '';
      for (const d of docs) {
        let part = d.body ? d.body.innerText : '';
        if (arg.exclude) for (const el of d.querySelectorAll(arg.exclude)) if (el.innerText) part = part.split(el.innerText).join('\n');
        text += part + '\n';
      }
      text = text.replace(/[’‘]/g, "'");
      const hits = {};
      for (const [name, rules] of Object.entries(arg.sets)) {
        hits[name] = (rules || []).some((rule) => (rule.s ? !!find(rule, false) : new RegExp(rule.t, 'i').test(text)));
      }
      return { hits, host: location.hostname };
    }
    case 'click': {
      const el = first(arg.rules, true);
      if (el) el.click();
      return !!el;
    }
    case 'clickAll': {
      let clicked = 0;
      for (const rule of arg.rules || []) {
        const el = find(rule, true);
        if (el) { el.click(); clicked++; }
      }
      return clicked;
    }
    case 'value': {
      const el = first(arg.rules, false);
      return el ? { found: true, value: String(el.value !== undefined ? el.value : el.innerText || '') } : { found: false, value: '' };
    }
    case 'focus': {
      const el = first(arg.rules, true);
      if (!el) return false;
      el.focus();
      if (el.select) el.select();
      else el.ownerDocument.execCommand('selectAll');
      return true;
    }
    case 'chat': {
      return all(arg.message).slice(-100).map((el) => {
        // The id of the platform tells a repeated message from the one already read.
        const keyed = el.closest('[data-message-id], [data-mid]');
        const id = keyed ? keyed.getAttribute('data-message-id') || keyed.getAttribute('data-mid') : '';
        let sender = '';
        for (let node = el, i = 0; node && i < 5 && !sender; node = node.parentElement, i++) sender = textOf(node, arg.sender);
        return { id, sender, text: textOf(el, arg.text) || (el.innerText || '').trim() };
      }).filter((m) => m.text);
    }
    case 'names': {
      return all(arg.tile).filter((el) => !arg.speaking || el.matches(arg.speaking) || el.querySelector(arg.speaking) || el.closest(arg.speaking))
        .map((el) => (arg.name ? textOf(el, arg.name) : (el.innerText || el.getAttribute('aria-label') || '').trim()).split('\n')[0])
        .filter(Boolean).slice(0, 100);
    }
    case 'count': {
      const el = all(arg.selector).find(shown);
      const n = el ? parseInt(el.innerText, 10) : NaN;
      return Number.isFinite(n) ? n : -1;
    }
    default:
      return null;
  }
})
