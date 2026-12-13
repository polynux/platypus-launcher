// Injected by Platypus's core into every document under the bridge target
// (protocol 1.26), before the page's own scripts: Ubisoft's ConnectView
// shell, then Platypus's bridge page after the login swap. It relays bridge
// traffic to the plugin through window.__platypus as
// {d: "n" (native -> page) | "u" (page -> native), n: name, p: payload}.
// Only the fields the plugin needs leave the page (tickets, session ids
// and emails never do); every other message travels as its name alone.
// Ported from the research recorder's hook.js
// (docs/research/ubisoft-light-client.md §9).
if (!window.__platypusUbi) {
  window.__platypusUbi = 1;
  var keep = {
    QueryResultPassAuthenticate: ['myIsSuccess', 'myErrorCode'],
    QueryDeleteSecureStorageItem: ['myKey'],
    MessageDownloadSetupLanguageRequired: ['myGameId', 'myLanguages', 'myInstalledLanguages'],
    MessageDownloadSetupInstallDirRequired: ['myGameId', 'myInstallDir', 'myRequiredDiskSpaceInBytes', 'myAvailableDiskSpaceInBytes'],
    MessageDownloadSetupLicensesAcceptanceRequired: ['myGameId', 'myLicenses'],
    MessageDownloadProgress: ['myId', 'myGameId', 'myProgress'],
    QueryResultDownloadProgress: ['myGameId', 'myIsPaused', 'myProgress'],
    MessageInstallCompleted: ['myGameId'],
    MessageDownloadCompleted: ['myGameId'],
    MessageGameStateUpdated: ['myGameId', 'myState'],
    MessageConfirmUninstallGame: ['myGameId', 'myUplayId'],
    MessageGameUninstalled: ['myGameId', 'myUplayId'],
    MessagePlayStart: ['myGameId'],
    MessagePlaySessionStarted: ['myGameId'],
    MessagePlaySessionEnded: ['myGameId'],
    MessagePlayEnd: ['myGameId', 'myGameIsNotInPlayableState']
  };
  var parse = function (x) {
    if (typeof x !== 'string') return x;
    try { return JSON.parse(x); } catch (e) { return null; }
  };
  var emit = function (dir, name, payload) {
    try {
      var pick = keep[name], p = null;
      if (pick && payload && typeof payload === 'object') {
        p = {};
        for (var i = 0; i < pick.length; i++) if (payload[pick[i]] !== undefined) p[pick[i]] = payload[pick[i]];
      }
      if (typeof window.__platypus === 'function') window.__platypus(JSON.stringify({ d: dir, n: String(name), p: p }));
    } catch (e) {}
  };
  // A message as (name, payload) or as one object naming itself.
  var relay = function (dir, a, b) {
    var obj = parse(b), name = a;
    if (a && typeof a === 'object') { obj = a; name = a.myQueryResultName || a.myQueryName || a.myMessageName; }
    emit(dir, name, obj);
  };
  // native -> page: window.umpMessage(name, obj, 1) (remote shell) and
  // window.uplayMessage(name, obj); the page assigns them, so a setter
  // wraps whatever it assigns, and a poll catches a plain data property.
  var wrapIn = function (f) {
    if (typeof f !== 'function' || f.__pbW) return f;
    var g = function (a, b) { relay('n', a, b); return f.apply(this, arguments); };
    g.__pbW = true;
    return g;
  };
  ['umpMessage', 'uplayMessage'].forEach(function (n) {
    var cur = wrapIn(window[n]);
    try {
      Object.defineProperty(window, n, { configurable: true, enumerable: true,
        get: function () { return cur; }, set: function (v) { cur = wrapIn(v); } });
    } catch (e) {}
  });
  var poll = setInterval(function () {
    ['umpMessage', 'uplayMessage'].forEach(function (n) {
      try {
        var d = Object.getOwnPropertyDescriptor(window, n);
        if (d && 'value' in d && d.writable && typeof d.value === 'function' && !d.value.__pbW) window[n] = wrapIn(d.value);
      } catch (e) {}
    });
  }, 250);
  setTimeout(function () { clearInterval(poll); }, 120000);
  // page -> native from Ubisoft's shell: window.umpUiMessage is native and
  // can't be wrapped, but the shell's upc instance sends through
  // privSendMessage (it sets window.upc before it binds umpMessage).
  var upcInst = window.upc;
  var wrapOut = function (o) {
    if (!o || o.__pbP) return;
    try { o.__pbP = true; } catch (e) {}
    try {
      var f = o.privSendMessage;
      if (typeof f === 'function') o.privSendMessage = function (a, b) { relay('u', a, b); return f.apply(this, arguments); };
    } catch (e) {}
  };
  try {
    Object.defineProperty(window, 'upc', { configurable: true,
      get: function () { return upcInst; },
      set: function (v) { upcInst = v; if (v && v.constructor && v.constructor.name !== 'LegacyUPC') wrapOut(v); } });
  } catch (e) {}
  // The plugin's own sends: queries get myQueryName and a dispatch id and
  // go with context 1, messages get myMessageName and context -1.
  window.__pbSend = function (name, obj, ctx) {
    var p = obj || {}, q = name.indexOf('Query') === 0;
    if (q) {
      p.myQueryName = p.myQueryName || name;
      if (p.myDispatchId == null) p.myDispatchId = (window.__pbDispatch = (window.__pbDispatch || 1000) + 1);
    } else {
      p.myMessageName = p.myMessageName || name;
    }
    window.umpUiMessage(name, JSON.stringify(p), ctx == null ? (q ? 1 : -1) : ctx);
    return p.myDispatchId || null;
  };
}
