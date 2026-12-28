// Injected by Platypus's core into every document under the bridge target
// (protocol 1.26), before the page's own scripts: Ubisoft's ConnectView
// shell, then Platypus's bridge page after the login swap. It relays the
// client's native -> page traffic to the plugin through window.__platypus
// as {d: "n", n: name, p: payload}. Page -> native traffic isn't seen: the
// shell calls the native window.umpUiMessage directly, which can't be
// wrapped.
// Only the fields the plugin needs leave the page (tickets, session ids
// and emails never do); every other message travels as its name alone.
// Ported from the research recorder's hook.js
// (docs/research/ubisoft-light-client.md §9).
if (!window.__platypusUbi) {
  window.__platypusUbi = 1;
  var keep = {
    QueryResultPassAuthenticate: ['myIsSuccess', 'myErrorCode'],
    MessageDownloadSetupLanguageRequired: ['myGameId', 'myLanguages', 'myInstalledLanguages'],
    MessageDownloadSetupInstallDirRequired: ['myGameId', 'myInstallDir', 'myRequiredDiskSpaceInBytes', 'myAvailableDiskSpaceInBytes'],
    MessageDownloadSetupLicensesAcceptanceRequired: ['myGameId', 'myLicenses'],
    MessageDownloadProgress: ['myId', 'myGameId', 'myProgress'],
    QueryResultDownloadProgress: ['myGameId', 'myIsPaused', 'myProgress'],
    MessageInstallCompleted: ['myGameId'],
    MessageDownloadCompleted: ['myGameId'],
    MessageGameStateUpdated: ['myGameId', 'myState', 'myInstallDir', 'myIsDownloadNeeded'],
    MessageGameDownloadAdded: ['myDownload'],
    MessageGameDownloadActiveChanged: ['myId'],
    MessageDownloadStateUpdated: ['myId', 'myState'],
    MessageDownloadQueueUpdated: ['myUpdateType', 'myDownloads'],
    QueryResultGetDownloadQueue: ['myIsPaused', 'myDownloads'],
    MessageDownloadFailed: ['myId', 'myError'],
    MessageDownloadSetupFailed: ['myGameId', 'myError'],
    MessageNewerVersionPartiallyDownloaded: ['myGameId'],
    QueryResultGetGameAutoPatchSettings: ['myProductId', 'myEnabled'],
    MessageVerifyingGame: ['myGameId'],
    MessageVerifyGameProgress: ['myGameId', 'myTotalProgress'],
    MessageVerifyGameCompleted: ['myGameId', 'myCorruptedMandatoryFilesCount', 'myCorruptedOptionalFilesCount'],
    MessageVerifyGameFailed: ['myGameId'],
    MessageVerifyGameCancelled: ['myGameId'],
    MessageGamePatchInfo: ['myGameId', 'myIsForced', 'myIsRequired'],
    MessageConfirmUninstallGame: ['myGameId', 'myUplayId'],
    MessageGameUninstalled: ['myGameId', 'myUplayId'],
    MessagePlayStart: ['myGameId'],
    MessagePlaySessionStarted: ['myGameId'],
    MessagePlaySessionEnded: ['myGameId'],
    MessagePlayEnd: ['myGameId', 'myGameIsNotInPlayableState'],
    QueryResultGetConnectGameStateInfo: ['myGamesMap']
  };
  // Fields holding a map or a list of entries, or a single one: only these
  // fields of each entry leave the page (the library's public catalogue data
  // and install state, the downloads' state).
  var download = ['myId', 'myGameId', 'myState', 'myIsActive'];
  var entries = {
    myGamesMap: ['myName', 'myState', 'myInstallationFolder', 'myExecutableList', 'myHasPendingPatch', 'myIsDownloadNeeded', 'myIsAutoPatchEnabled'],
    myDownloads: download,
    myDownload: download
  };
  var pickEntries = function (key, v) {
    var f = entries[key];
    if (!f) return v;
    if (!v || typeof v !== 'object') return null;
    if (key === 'myDownload') return pickEntries('myDownloads', [v])[0];
    var out = Array.isArray(v) ? [] : {};
    for (var k in v) {
      if (!Object.prototype.hasOwnProperty.call(v, k) || !v[k] || typeof v[k] !== 'object') continue;
      var e = {};
      for (var j = 0; j < f.length; j++) if (v[k][f[j]] !== undefined) e[f[j]] = v[k][f[j]];
      // Of each executable, only its index and its name in the client's own
      // list leave the page (no paths, no arguments).
      if (Array.isArray(e.myExecutableList)) {
        e.myExecutableList = e.myExecutableList.map(function (x) { return { myIndex: x && x.myIndex, myDescription: x && x.myDescription }; });
      }
      out[k] = e;
    }
    return out;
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
        for (var i = 0; i < pick.length; i++) if (payload[pick[i]] !== undefined) p[pick[i]] = pickEntries(pick[i], payload[pick[i]]);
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
  // The driver's ping: a page that is stuck never answers it.
  window.__pbAlive = function () { return 1; };
  // Ubisoft's password form: the shell shows it (inside shadow roots) when
  // no saved session is left, and tells the client nothing. Once it stayed
  // on screen for three looks, the plugin hears its name, and nothing of the
  // form. One that is only prepared (no size, hidden) doesn't count.
  var shown = function (el) {
    var r = el.getBoundingClientRect();
    if (!el.isConnected || r.width <= 0 || r.height <= 0) return false;
    if (typeof el.checkVisibility === 'function') return el.checkVisibility({ opacityProperty: true, visibilityProperty: true });
    var s = getComputedStyle(el);
    return s.display !== 'none' && s.visibility === 'visible';
  };
  var hasPassword = function (root) {
    var all = root.querySelectorAll('*');
    for (var i = 0; i < all.length; i++) {
      if (all[i].matches('input[type=password]') && shown(all[i])) return true;
      if (all[i].shadowRoot && hasPassword(all[i].shadowRoot)) return true;
    }
    return false;
  };
  var looks = 0;
  var formPoll = setInterval(function () {
    looks = hasPassword(document) ? looks + 1 : 0;
    if (looks < 3) return;
    clearInterval(formPoll);
    emit('n', 'PlatypusSignInForm', null);
  }, 1000);
  setTimeout(function () { clearInterval(formPoll); }, 300000);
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
