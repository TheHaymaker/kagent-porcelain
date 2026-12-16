package setupbrowser

import (
	"encoding/json"
	"fmt"
	"regexp"
)

// Masking keeps secrets out of the frames the person sees. Three layers:
//
//  1. A stylesheet, added before any page script runs, blurs and dots
//     password boxes, read-only inputs (where providers show a new token)
//     and anything marked data-wb-mask.
//  2. A watcher in the page marks any input, or element whose text,
//     matches a secret pattern (such as GitLab's glpat- tokens) with
//     data-wb-mask. It runs on DOM changes and before every paint.
//  3. Before each frame is passed on, the browser checks the page: if a
//     match is visible without its mask, the frame is dropped and the
//     panel says the view is held.

// DefaultSecretPatterns match tokens the setup browser may show. They are
// JavaScript and Go regular expressions both (no flags, no lookaround).
var DefaultSecretPatterns = []string{
	`glpat-[0-9A-Za-z_\-.]{20,}`, // GitLab personal, project and group tokens
	`gl[a-z]{2,4}-[0-9A-Za-z_\-]{20,}`,
	`ghp_[0-9A-Za-z]{30,}`, // GitHub tokens, for the GitHub recipes
	`github_pat_[0-9A-Za-z_]{30,}`,
}

// maskConfig is what the page scripts read.
type maskConfig struct {
	Patterns  []string `json:"patterns"`
	Selectors []string `json:"selectors"`
}

func checkPatterns(ps []string) error {
	for _, p := range ps {
		if _, err := regexp.Compile(p); err != nil {
			return fmt.Errorf("secret pattern %q: %w", p, err)
		}
	}
	return nil
}

// maskScript is added to every new document. It must not depend on
// anything the page defines, and it defines nothing the page can reach
// but one frozen marker.
func maskScript(c maskConfig) string {
	b, _ := json.Marshal(c)
	return fmt.Sprintf(`(function(cfg){
  if (window.__wbMasked) return;
  Object.defineProperty(window, '__wbMasked', {value: true, writable: false, configurable: false});
  const pats = cfg.patterns.map(p => new RegExp(p));
  const hit = s => !!s && pats.some(p => p.test(s));
  const sel = ['[data-wb-mask]', 'input[type=password]', 'input[readonly]', 'textarea[readonly]',
    'input[autocomplete*=password]', 'input[autocomplete=one-time-code]'].concat(cfg.selectors || []).join(',');
  const css = sel + '{-webkit-text-security:disc !important; filter:blur(6px) !important;}';
  const install = () => {
    const root = document.documentElement;
    if (!root) return false;
    if (document.getElementById('__wb_mask_css')) return true;
    const st = document.createElement('style');
    st.id = '__wb_mask_css';
    st.textContent = css;
    root.appendChild(st);
    return true;
  };
  if (!install()) {
    new MutationObserver((_, mo) => { if (install()) mo.disconnect(); }).observe(document, {childList: true, subtree: true});
  }
  const markText = node => {
    if (node.nodeType === 3) { if (hit(node.nodeValue) && node.parentElement) node.parentElement.setAttribute('data-wb-mask', ''); return; }
    if (node.nodeType !== 1) return;
    const w = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
    for (let t = w.nextNode(); t; t = w.nextNode()) if (hit(t.nodeValue) && t.parentElement) t.parentElement.setAttribute('data-wb-mask', '');
  };
  const markFields = () => {
    for (const el of document.querySelectorAll('input, textarea')) if (hit(el.value)) el.setAttribute('data-wb-mask', '');
  };
  const start = () => {
    if (!document.documentElement) return;
    install();
    markText(document.documentElement);
    new MutationObserver(ms => { for (const m of ms) {
      if (m.type === 'characterData') markText(m.target);
      for (const n of m.addedNodes) markText(n);
    } markFields(); }).observe(document.documentElement, {childList: true, subtree: true, characterData: true});
    const tick = () => { markFields(); if (!document.getElementById('__wb_mask_css')) install(); requestAnimationFrame(tick); };
    requestAnimationFrame(tick);
  };
  if (document.documentElement) start(); else document.addEventListener('readystatechange', start, {once: true});
  // Keep the run in this one tab: new windows open here instead.
  window.open = function(u) { if (u) location.assign(String(u)); return null; };
  document.addEventListener('click', e => {
    for (const el of e.composedPath()) if (el && el.tagName === 'A' && el.target && el.target !== '_self') { el.target = '_self'; break; }
  }, true);
})(%s);`, b)
}

// checkScript returns true when no secret is visible without its mask.
// It runs before each frame is passed on.
func checkScript(c maskConfig) string {
	b, _ := json.Marshal(c)
	return fmt.Sprintf(`(function(cfg){
  const pats = cfg.patterns.map(p => new RegExp(p));
  const hit = s => !!s && pats.some(p => p.test(s));
  if (!document.documentElement) return true;
  if (!document.getElementById('__wb_mask_css')) {
    // No stylesheet yet: safe only if nothing on the page looks like a secret.
    if (document.querySelector('input[type=password]')) return false;
  }
  const shown = el => { const r = el.getBoundingClientRect(); const st = getComputedStyle(el);
    return r.width > 0 && r.height > 0 && st.visibility !== 'hidden' && st.display !== 'none'; };
  const masked = el => { const st = getComputedStyle(el);
    return st.webkitTextSecurity === 'disc' || (st.filter || '').includes('blur'); };
  const coveredBy = el => { for (let e = el; e && e.nodeType === 1; e = e.parentElement) if (masked(e)) return true; return false; };
  for (const el of document.querySelectorAll('input, textarea')) {
    if (el.type === 'password' && hit(el.value)) continue;
    if (hit(el.value) && shown(el) && !coveredBy(el)) return false;
  }
  const w = document.createTreeWalker(document.documentElement, NodeFilter.SHOW_TEXT);
  for (let t = w.nextNode(); t; t = w.nextNode()) {
    if (hit(t.nodeValue) && t.parentElement && shown(t.parentElement) && !coveredBy(t.parentElement)) return false;
  }
  return true;
})(%s)`, b)
}
