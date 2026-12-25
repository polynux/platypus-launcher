// CDP driver (issue #69): the smallest thing that drives the sandbox app.
// Node's built-in WebSocket and fetch only, no new dependency. It connects
// to the sandbox's remote-debugging port, evaluates JS in the main window,
// waits for text, clicks, types and screenshots to PNG.
export class Cdp {
  constructor(url, ws) {
    this.url = url;
    this.ws = ws;
    this.nextId = 0;
    this.pending = new Map();
    ws.onmessage = (ev) => {
      let m;
      try { m = JSON.parse(ev.data); } catch { return; }
      if (m.id != null && this.pending.has(m.id)) {
        const p = this.pending.get(m.id);
        this.pending.delete(m.id);
        if (m.error) p.reject(new Error(`CDP ${m.method ?? ''}: ${JSON.stringify(m.error)}`));
        else p.resolve(m.result);
      }
    };
  }

  static async connect(debugPort, { timeoutMs = 60000 } = {}) {
    const end = Date.now() + timeoutMs;
    let lastErr;
    while (Date.now() < end) {
      try {
        const res = await fetch(`http://127.0.0.1:${debugPort}/json/list`);
        if (res.ok) {
          const targets = await res.json();
          const pages = targets.filter((t) => t.type === 'page' && t.webSocketDebuggerUrl);
          // The main window is the app page (app:// or the Vite dev URL);
          // DevTools and background pages never match first.
          const pick = pages.find((t) => (t.url ?? '').includes('app://'))
            || pages.find((t) => /127\.0\.0\.1:\d+/.test(t.url ?? ''))
            || pages[0];
          if (pick) {
            const ws = new WebSocket(pick.webSocketDebuggerUrl);
            await new Promise((resolve, reject) => {
              ws.onopen = () => resolve();
              ws.onerror = (e) => reject(new Error(`CDP websocket failed: ${e?.message ?? e}`));
            });
            const cdp = new Cdp(pick.url, ws);
            try {
              await cdp.send('Page.enable', {});
              await cdp.send('Runtime.enable', {});
            } catch {}
            return cdp;
          }
        }
      } catch (e) { lastErr = e; }
      await new Promise((r) => setTimeout(r, 500));
    }
    throw new Error(`CDP: no debuggable page on :${debugPort} (${lastErr?.message ?? 'empty list'})`);
  }

  send(method, params = {}) {
    const id = ++this.nextId;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.ws.send(JSON.stringify({ id, method, params }));
      setTimeout(() => {
        if (this.pending.has(id)) {
          this.pending.delete(id);
          reject(new Error(`CDP timeout: ${method}`));
        }
      }, 30000);
    });
  }

  // Evaluate a function body in the page and return its JSON value. The fn
  // runs as `(...args) => result`; set awaitPromise when it returns one.
  async evaluate(fn, args = [], { awaitPromise = true } = {}) {
    const expression = `(${fn})(${args.map((a) => JSON.stringify(a)).join(',')})`;
    const r = await this.send('Runtime.evaluate', {
      expression,
      awaitPromise,
      returnByValue: true,
      userGesture: true,
    });
    if (r.exceptionDetails) {
      const t = r.exceptionDetails.exception?.description
        ?? r.exceptionDetails.text ?? JSON.stringify(r.exceptionDetails);
      throw new Error(`evaluate threw: ${t}\n  in: ${expression.slice(0, 300)}`);
    }
    return r.result?.value;
  }

  async waitFor(fn, args = [], { timeoutMs = 30000, pollMs = 500, label = 'condition' } = {}) {
    const end = Date.now() + timeoutMs;
    let last;
    while (Date.now() < end) {
      try {
        last = await this.evaluate(fn, args);
        if (last) return last;
      } catch (e) { last = e; }
      await new Promise((r) => setTimeout(r, pollMs));
    }
    throw new Error(`CDP waitFor timed out (${label}): ${last instanceof Error ? last.message : JSON.stringify(last)?.slice(0, 200)}`);
  }

  waitForText(text, opts = {}) {
    // innerText respects CSS text-transform (headings render UPPERCASE), so
    // match case-insensitively: steps name the words users read.
    return this.waitFor(
      (t) => (document.body?.innerText ?? '').toLowerCase().includes(t.toLowerCase()) ? true : false,
      [text],
      { label: `text ${JSON.stringify(text)}`, ...opts },
    );
  }

  // Click the first element matching a CSS selector (scrolls it into view).
  async click(selector, { timeoutMs = 30000 } = {}) {
    await this.waitFor(
      (s) => { const el = document.querySelector(s); return el ? true : false; },
      [selector],
      { timeoutMs, label: `selector ${selector}` },
    );
    const ok = await this.evaluate((s) => {
      const el = document.querySelector(s);
      if (!el) return false;
      el.scrollIntoView({ block: 'center' });
      el.click();
      return true;
    }, [selector]);
    if (!ok) throw new Error(`CDP click missed: ${selector}`);
  }

  // Wait for an enabled control by its name: the whole visible text or the
  // aria-label, matched exactly unless a RegExp is given. `within` limits the
  // search to the last element matching a selector (the top dialog). Returns
  // the control's middle; one covered by something else doesn't count.
  async find(name, { within = 'body', timeoutMs = 30000 } = {}) {
    const re = name instanceof RegExp ? [name.source, name.flags] : null;
    const label = `control ${name}${within === 'body' ? '' : ` in ${within}`}`;
    return this.waitFor((n, re, within) => {
      const root = [...document.querySelectorAll(within)].at(-1);
      const roles = ['button', 'a', 'input', '[role=menuitem]', '[role=option]', '[role=tab]', '[role=checkbox]', '[role=radio]'];
      const match = (s) => (re ? new RegExp(re[0], re[1]).test(s) : s === n);
      const hit = [...(root?.querySelectorAll(roles.join(',')) ?? [])].find((el) =>
        !el.disabled && el.getClientRects().length > 0
        && [(el.innerText ?? '').trim().replace(/\s+/g, ' '), el.getAttribute('aria-label') ?? ''].some((s) => s && match(s)));
      if (!hit) return false;
      hit.scrollIntoView({ block: 'nearest' });
      const r = hit.getBoundingClientRect();
      const [x, y] = [r.left + r.width / 2, r.top + r.height / 2];
      const top = document.elementFromPoint(x, y);
      if (!hit.contains(top)) throw new Error(`covered by ${top?.outerHTML.slice(0, 120)}`);
      return { x, y };
    }, [re ? '' : name, re, within], { timeoutMs, pollMs: 200, label });
  }

  // Press a control found by its name with a real mouse click, like a user:
  // menus open on it, and a covered control fails the step.
  async press(name, opts) {
    const at = await this.find(name, opts);
    for (const type of ['mouseMoved', 'mousePressed', 'mouseReleased']) {
      await this.send('Input.dispatchMouseEvent', { type, ...at, button: type === 'mouseMoved' ? 'none' : 'left', clickCount: type === 'mouseMoved' ? 0 : 1 });
    }
  }

  // Type into an input/textarea matching a selector: focuses, replaces the
  // value and fires the events React listens for.
  async type(selector, text) {
    await this.click(selector);
    const ok = await this.evaluate((s, v) => {
      const el = document.querySelector(s);
      if (!el) return false;
      el.focus();
      const setter = Object.getOwnPropertyDescriptor(
        el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype, 'value')?.set
        ?? Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'value')?.set;
      // Fall back to a direct set when the prototype chain hides it.
      if (setter) setter.call(el, v);
      else el.value = v;
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
      return true;
    }, [selector, text]);
    if (!ok) throw new Error(`CDP type missed: ${selector}`);
  }

  async screenshot(path) {
    const { writeFileSync, mkdirSync } = await import('node:fs');
    const { dirname } = await import('node:path');
    const r = await this.send('Page.captureScreenshot', { format: 'png' });
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, Buffer.from(r.data, 'base64'));
    return path;
  }

  close() {
    try { this.ws.close(); } catch {}
  }
}
