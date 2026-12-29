// i18n: converted
import { useState, useEffect, useRef, useCallback, useMemo } from 'react';
import { Effect } from 'effect';
import { Shell, SourceFooter } from './components/Shell';
import { AtlasFriendsPanel, AtlasChatView } from './components/AtlasFriendsPanel';
import { offers } from './lib/capabilities';
import { Dashboard } from './components/Dashboard';
import { LibraryView, type LibraryMode } from './components/LibraryView';
import { LibraryListDetail } from './components/LibraryListDetail';
import { AtlasLibraryPage } from './components/AtlasLibraryViews';
import { useLibraryFilters } from './components/useLibraryFilters';
import { GamePage, invalidateGameDetailsCache } from './components/GamePage';
import { StoreView } from './components/StoreView';
import { StoresPage } from './components/StoresPage';
import { AddGameModal, type AddGameOptions } from './components/AddGameModal';
import { addGameFlow } from './lib/addGame';
import { ActivityView } from './components/ActivityView';
import { PluginsView } from './components/PluginsView';
import { FixesView } from './components/FixesView';
import { StorageView } from './components/StorageView';
import { SystemView } from './components/SystemView';
import { LauncherSettingsView } from './components/LauncherSettingsView';
import { DownloadsView, jobKindKey } from './components/DownloadsView';
import { CloudSavesHost } from './components/CloudSavesHost';
import { FriendsModal } from './components/FriendsModal';
import { RedeemDialog } from './components/RedeemDialog';
import { CollectionsDialog } from './components/CollectionsDialog';
import { CommandPalette } from './components/CommandPalette';
import { collectionCounts, staleTitles } from './lib/collections';
import { ChatPanel } from './components/ChatPanel';
import { FamilyWarningHost } from './components/FamilyWarningHost';
import { TermsHost } from './components/TermsHost';
import { LaunchChoiceHost } from './components/LaunchChoiceHost';
import { JobTermsHost } from './components/JobTermsDialog';
import { cx, EmptyState } from './components/ui';
import { Button } from './components/ds/button';
import { TooltipProvider } from './components/ds/tooltip';
import { onEvent } from './effect/bridge';
import { LauncherApi, onActivity, onCloud, onJobs, onLibrary, onLibraryPartial, onNotice, onPlaytime, onSession, onSocial } from './effect/runtime';
import type { types as gen } from './gen/models';
import { reconcileViews, upsertView } from './lib/social';
import { ensureTerms } from './lib/termsRequest';
import { chooseLaunch } from './lib/launchChoice';
import { friendNameOf, useChat } from './lib/useChat';
import { useInviteToasts } from './lib/useInvites';
import { friendInvite, joinDecision } from './lib/invites';
import { isLiveState } from './lib/sessions';
import { usePauseWhileGameRuns } from './lib/pauseWhileHidden';
import { gameJob, localizedJob, optimisticGamesAfterJob, withoutFinishedJobs } from './lib/jobs';
import { attentionIssues, countByStore, heroImages, mergeAttentionSignals, mergeCloudEvent, needsAttention, mergeCopies, mergeCustomization, mergePlaytime, mergeRescannedGames, mergeSavedSettings } from './lib/games';
import type { ActivityEvent, Collection, Game, GameSettings, Job, Library, Notice, ProtonVersion, RemoveOptions, SessionEvent, SocialFriend, SocialStatus, SocialView, SourceWarning, StorePlugin, Tweak, View } from './types';
import { useTranslation } from 'react-i18next';
import { applyLanguage, loadSessionInfo } from './lib/i18n';
import { loadTheme } from './lib/theme';
import { LibrarySkeleton } from './components/LibrarySkeleton';
import { useNetState } from './components/useNetState';
import { errorToastParts } from './lib/plainError';
import { codedText, coreErrMsg, noticeText } from './lib/coreError';
import { Toaster } from './components/ds/sonner';
import { Modal } from './components/Modal';
import { useVariant } from './lib/theme';
import { useGameTone } from './lib/gameTone';
import type { GameSettingsTab } from './lib/gameSettingsTabs';
import { notify as toastNotify, type LegacyKind as NoticeKind, type NotifyOptions } from './lib/notify';
import { acceptTermsActionFor, loginActionFor, setStoreLoginOpener } from './lib/storeLogin';
import { X } from 'lucide-react';
import { RouterProvider, useRouter } from '@tanstack/react-router';
import { createAppRouter, useSetView, useView, viewToLocation } from './router';
import {
  activateFocused,
  focusFirstInView,
  handleBackAction,
  installControllerKeyboard,
  nextSection,
  sectionOf,
} from './lib/spatialNav';
import { dispatchPadArrow, useGamepad } from './lib/useGamepad';

const CORE_KIND_TO_TYPE: Record<string, ActivityEvent['type']> = {
  session: 'session', install: 'download', update: 'update', verify: 'update',
  move: 'download', uninstall: 'remove', cloud: 'cloud', achievement: 'unlock', add: 'add',
};

/** What the notice of a finished job says, by kind (downloads.json). */
const JOB_DONE_KEY: Record<string, string> = {
  install: 'installed', update: 'updated', uninstall: 'uninstalled', verify: 'verified', move: 'moved',
  backup: 'backedUp', restore: 'restored', remove: 'removed', workshop: 'synced',
  'runner-install': 'installed', 'client-setup': 'setUp',
};

/** One persisted feed row as the UI shows it (issues #145, #151). Exported
 *  for tests: it is the same converter the App uses, with the same i18n. */
export function toActivityRow(
  e: gen.ActivityEvent,
  byId: Map<string, Game>,
  t: (key: string, opts?: Record<string, unknown>) => string,
): ActivityEvent {
  const type = CORE_KIND_TO_TYPE[e.kind] ?? 'scan';
  const title = byId.get(e.game_id ?? '')?.title ?? e.args?.title ?? e.game_id ?? '';
  const verb = (k: string) => {
    if (k === 'update' && e.args?.auto) return t('activity:log.jobVerbAutoUpdated');
    switch (k) {
      case 'install': return t('activity:log.jobVerbInstalled');
      case 'update': return t('activity:log.jobVerbUpdated');
      case 'uninstall': return t('activity:log.jobVerbUninstalled');
      case 'verify': return t(e.args?.repair ? 'activity:log.jobVerbRepaired' : 'activity:log.jobVerbVerified');
      case 'move': return t('activity:log.jobVerbMoved');
      case 'workshop': return t('activity:log.jobVerbSynced');
      default: return k;
    }
  };
  let detail = '';
  let meta: string | undefined;
  let session: ActivityEvent['session'];
  if (e.kind === 'session') {
    detail = t('activity:log.sessionStopped', { title });
    const secs = Number(e.args?.seconds ?? 0);
    const minutes = secs > 0 ? Math.max(1, Math.round(secs / 60)) : 0;
    if (minutes > 0) meta = t('activity:log.sessionMinutes', { count: minutes });
    session = { phase: 'ended', minutes };
  } else if (e.kind === 'install' || e.kind === 'update' || e.kind === 'uninstall' || e.kind === 'verify' || e.kind === 'move' || e.kind === 'workshop') {
    detail = t('activity:log.jobDone', { action: verb(e.kind), title });
    meta = e.args?.store ?? e.args?.version;
  } else if (e.kind === 'cloud') {
    const files = Number(e.args?.files ?? 0);
    if (e.text_key === 'activity:log.cloudConflict') {
      detail = t('activity:log.cloudConflict', { title });
    } else {
      detail = t(e.text_key, { title, count: files });
    }
  } else {
    detail = t(e.text_key, { title, ...(e.args ?? {}) });
    meta = e.args?.message ?? e.args?.store;
  }
  // Stable ids (A6): stored rows keep their core id in a high lane, synth
  // session rows keep their negative id; the ephemeral log owns the low lane.
  return { id: (e.id ?? 0) >= 0 ? 1e12 + (e.id ?? 0) : (e.id ?? 0), ts: e.ts, type, game: e.game_id || title || undefined, detail, meta, ...(session && { session }) };
}

export function AppContent() {
  const view = useView();
  const setView = useSetView();
  const router = useRouter();
  const viewKey = JSON.stringify(view);
  const { t, i18n } = useTranslation(['nav', 'common', 'activity']);
  const [games, setGames] = useState<Game[]>([]);
  const [runners, setRunners] = useState<ProtonVersion[]>([]);
  const [plugins, setPlugins] = useState<StorePlugin[]>([]);
  const [social, setSocial] = useState<SocialView[]>([]);
  const [friendsOpen, setFriendsOpen] = useState(false);
  const [redeemOpen, setRedeemOpen] = useState(false);
  // Collections (issue #45): the list from settings, and the dialog (for one game, or the manager).
  const [collections, setCollections] = useState<Collection[]>([]);
  const [collectionsDialog, setCollectionsDialog] = useState<{ gameId?: string; mode?: 'new' } | null>(null);
  // Sources that failed to list (a logged-out plugin) on the last scan.
  const [warnings, setWarnings] = useState<SourceWarning[]>([]);
  const [coreJobs, setJobs] = useState<Job[]>([]);
  const jobs = useMemo(() => coreJobs.map(localizedJob), [coreJobs, i18n.language]);
  const [loaded, setLoaded] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [lastScan, setLastScan] = useState<number | null>(null);
  const [scanning, setScanning] = useState(false);

  // Atlas parity (issue #132): the footer shows the last scan and the
  // offline marker, from the same sources as the classic header.
  const { online } = useNetState();
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [settingsReturnView, setSettingsReturnView] = useState<View>({ name: 'dashboard' });
  const settingsPresentation = useVariant('settings.presentation');
  // The shell is a view (issue #104): its regions depend on shell.navigation.
  // Sidebar mode keeps today's row layout; topbar mode stacks the bar above
  // the main column.
  const shellNavigation = useVariant('shell.navigation');
  // Atlas list-detail (issue #126): the library is the list plus the stage.
  // The stage carries the live game state (Play becomes Stop with the
  // elapsed time), so issue #168 keys the "now running" toast here instead
  // of on the shell: a theme with the stage shows no toast, like Atlas.
  const libraryPresentation = useVariant('library.presentation');
  const isListDetail = libraryPresentation === 'list-detail';
  useEffect(() => {
    // The settings bounce replaces history (issue #140): going back from the
    // return view must not land on the bounced settings URL again.
    if (settingsPresentation !== 'page' && view.name === 'settings') {
      setSettingsOpen(true);
      const back = settingsReturnView.name === 'settings' ? { name: 'dashboard' } as View : settingsReturnView;
      void router.navigate({ ...(viewToLocation(back) as object), replace: true } as never);
    } else if (settingsPresentation === 'page' && settingsOpen) {
      setSettingsOpen(false);
      void router.navigate({ to: '/settings', replace: true } as never);
    }
  }, [settingsPresentation, settingsOpen, settingsReturnView, view.name, router]);
  // Mouse back/forward buttons (issue #140): Chromium fires mouseup 3/4 for
  // them; Electron doesn't always turn those into history navigations, so do
  // it here. Browser Alt+Left/Right already navigates natively.
  useEffect(() => {
    const onMouseUp = (e: MouseEvent) => {
      if (e.button === 3) {
        e.preventDefault();
        router.history.back();
      } else if (e.button === 4) {
        e.preventDefault();
        router.history.forward();
      }
    };
    window.addEventListener('mouseup', onMouseUp);
    return () => window.removeEventListener('mouseup', onMouseUp);
  }, [router]);
  // Controller navigation (issue #53): arrows move focus spatially (the one
  // shared handler, installed once), the pad translates into the same
  // actions. A activates, B backs out of the topmost layer else history,
  // LB/RB cycle the main sections in both presentations.
  useEffect(() => installControllerKeyboard(), []);
  // After a pad section switch or back-step, always move focus into the
  // new view: the old nav button survives the switch and would keep a stale
  // ring otherwise.
  const refocusView = useRef(false);
  useEffect(() => {
    if (!refocusView.current) return;
    refocusView.current = false;
    focusFirstInView();
  }, [viewKey]);
  const stepSection = useCallback(
    (delta: 1 | -1) => {
      refocusView.current = true;
      setView((v) => {
        const cur = sectionOf(v.name, v.name === 'game' ? v.from : undefined);
        const next = nextSection(cur, delta);
        if (next === cur) return v;
        return { name: next } as View;
      });
    },
    [],
  );
  // While a game has the focus, its pad presses are not for the launcher.
  const gameRuns = useRef(false);
  useGamepad((action) => {
    if (action === 'up' || action === 'down' || action === 'left' || action === 'right') {
      dispatchPadArrow(action);
    } else if (action === 'activate') {
      activateFocused();
    } else if (action === 'back') {
      handleBackAction(() => {
        refocusView.current = true;
        router.history.back();
      });
    } else if (action === 'prevSection') {
      stepSection(-1);
    } else {
      stepSection(1);
    }
  }, () => gameRuns.current && !document.hasFocus());
  const {
    ownership, setOwnership,
    source, setSource,
    selectedStores, setSelectedStores,
    tier: atlasTier, setTier: setAtlasTier,
    status: atlasStatus, setStatus: setAtlasStatus,
    lending: atlasLending, setLending: setAtlasLending,
    query: search, setQuery: setSearch,
    atlasView, setAtlasView: persistAtlasView,
    resetLibraryFilters: resetFilterState,
  } = useLibraryFilters();
  const [libraryMode, setLibraryMode] = useState<LibraryMode>('cards');

  const [addOpen, setAddOpen] = useState(false);
  // Games whose launch the core has not answered yet: it can download saves first.
  const [launchingIds, setLaunchingIds] = useState<ReadonlySet<string>>(new Set());
  // Games Platypus launched that are starting or running, keyed by game id.
  const [sessions, setSessions] = useState<Record<string, SessionEvent>>({});
  const [sessionFailures, setSessionFailures] = useState<Record<string, SessionEvent>>({});
  // Use less while hidden or unfocused (issue #49): animations, transitions
  // and videos pause while the page is hidden, or while blurred with a game
  // running. Polling loops check document.hidden before scheduling (see
  // PluginsView's QR poll); backgroundThrottling stays on in the shell.
  gameRuns.current = Object.keys(sessions).length > 0;
  usePauseWhileGameRuns(gameRuns.current);
  const [tweaks, setTweaks] = useState<Tweak[]>([]);
  const [dismissedHero, setDismissedHero] = useState<ReadonlySet<string>>(() => new Set());

  // Activity is real session events only (scans, launches, setting changes).
  const [activity, setActivity] = useState<ActivityEvent[]>([]);
  const eventId = useRef(0);
  const log = useCallback((e: Omit<ActivityEvent, 'id' | 'ts'>) => {
    setActivity((prev) => [{ ...e, id: ++eventId.current, ts: Date.now() }, ...prev].slice(0, 200));
  }, []);

  // The persisted feed (issues #145, #151): stored rows plus the playlog's
  // sessions, newest first. Rendered through the same rows as the ephemeral
  // log above, so yesterday's sessions survive a restart.
  const [feed, setFeed] = useState<gen.ActivityEvent[]>([]);
  const feedRows = useMemo(() => {
    // One id→game map for the whole batch (A1): no find per row per render.
    const byId = new Map(games.map((g) => [g.id, g]));
    return feed.map((e) => toActivityRow(e, byId, t));
  }, [feed, games, t]);
  const allActivity = useMemo(
    () => [...activity, ...feedRows].sort((a, b) => b.ts - a.ts).slice(0, 200),
    [activity, feedRows],
  );
  useEffect(() => {
    Effect.runPromise(LauncherApi.listActivity(0, 200)).then((rows) => setFeed(rows ?? [])).catch(() => {});
    return onActivity((e) => setFeed((prev) => [...prev, e].slice(-500)));
  }, []);

  // A refused install's "Log in" toast action (issue #175): the store whose
  // login flow the Plugins page should open for the user.
  const [loginRequestId, setLoginRequestId] = useState<string | null>(null);
  useEffect(() => setStoreLoginOpener((source) => {
    setLoginRequestId(source);
    setView({ name: 'plugins' });
  }), [setView]);
  // Every in-app notice goes through Sonner (issue #64): stacked top-right
  // toasts, newest on top. onNotify props stay (least churn) as a thin
  // wrapper: ok → success, err → error, busy → info.
  const notify = useCallback((msg: string, kind: NoticeKind = 'ok', options: NotifyOptions = {}) => {
    // An error toast says a plain sentence; the raw text rides as the
    // toast description, and the toast stays long enough to read it.
    // Known engine strings become sentences (audit F4), with the raw behind.
    const fallback = t('errors:fallback');
    if (kind === 'err') {
      const parts = errorToastParts(msg, fallback);
      toastNotify.error(parts.title, { description: parts.description ?? options.description, action: options.action });
      return;
    }
    if (kind === 'busy') {
      toastNotify.info(msg, options);
      return;
    }
    toastNotify.success(msg, options);
    // t is a dep: toasts follow a live language switch.
  }, [t]);

  const main = useRef<HTMLElement>(null);
  useEffect(() => { main.current?.scrollTo({ top: 0 }); }, [viewKey]);

  // Friends lists: the snapshot of every store that offers one, then each push.
  // A snapshot is merged with what the pushes already brought in, and it drops
  // the stores that are no longer ready (refreshSocial runs on a plugin change).
  const refreshSocial = useCallback(
    () => Effect.runPromise(LauncherApi.socialViews()).then((vs) => setSocial((list) => reconcileViews(list, vs)), () => {}),
    [],
  );
  const onPluginsChanged = useCallback((list: StorePlugin[]) => {
    setPlugins(list);
    void refreshSocial();
  }, [refreshSocial]);
  useEffect(() => {
    const unsubscribe = onSocial((v) => setSocial((list) => upsertView(list, v)));
    void refreshSocial();
    return unsubscribe;
  }, [refreshSocial]);

  // The startup scan shows the library of the sources that answered first (Steam
  // reads local files; a store plugin may wait on its store) instead of a
  // skeleton until the slowest one does. Later rescans keep what is shown.
  // It holds that scan's read while it is under way, else 0.
  const startupScan = useRef(0);
  // The library reads so far, and the newest one shown: a slow older read
  // never lands on a newer one.
  const libraryReads = useRef({ asked: 0, shown: 0 });
  // Settings come from disk; frontend-enriched fix_info is kept across
  // rescans (FE-5). Sideloaded games arrive from the backend now.
  const showLibrary = useCallback((read: number, lib: Library, saved: Record<string, GameSettings>) => {
    if (read <= libraryReads.current.shown) return;
    libraryReads.current.shown = read;
    setWarnings(lib.warnings);
    setGames((prev) => mergeRescannedGames(prev, lib.games, saved));
    setLoaded(true);
  }, []);
  // The settings writes so far. Saved settings win over the copy on screen, so
  // a read must not miss a write: it waits for the ones that are out, and
  // starts over when another began meanwhile.
  const settingsWrites = useRef<Promise<unknown>>(Promise.resolve());
  const readSettings = useCallback(async (): Promise<Record<string, GameSettings>> => {
    for (;;) {
      const writes = settingsWrites.current;
      await writes;
      const saved = await Effect.runPromise(LauncherApi.getGameSettings());
      if (writes === settingsWrites.current) return saved;
    }
  }, []);
  // The core changed saved settings by itself (a prefixes folder change pins
  // the existing prefixes, a preset fills in values).
  const refreshSettings = useCallback(() => {
    void readSettings().then((saved) => setGames((prev) => mergeSavedSettings(prev, saved)), () => {});
  }, [readSettings]);
  // One after the other: a partial listing never lands on a later one, nor on
  // a full read shown since the startup scan began (a store's client event).
  const partials = useRef<Promise<void>>(Promise.resolve());
  useEffect(
    () => {
      const wanted = () => libraryReads.current.shown < startupScan.current;
      return onLibraryPartial((lib) => {
        if (!wanted()) return;
        partials.current = partials.current.then(() => readSettings().catch(() => ({}))).then((saved) => {
          if (!wanted()) return;
          setGames((prev) => mergeRescannedGames(prev, lib.games, saved));
          setLoaded(true);
        });
      });
    },
    [readSettings],
  );

  // When a session started before this window mounted (CORE-1).
  const sessionStart = useRef<Record<string, number>>({});
  // reason is what the read is for: 'startup' fills an empty window,
  // 'rescan' is the manual Rescan (every source is listed again), 'update'
  // refreshes after something changed (a job, a pin, a plugin). An update
  // reads through the backend cache, so it re-lists only the source the
  // change invalidated; a rescan bypasses the cache.
  const loadData = useCallback(
    (reason: 'startup' | 'rescan' | 'update') => {
      setScanning(true);
      // Each source resolves independently: one rejection must not discard
      // the other three successes (FE-3). Settle each call on its own
      // promise so a single failure can't fail the batch.
      type Settled<A> = { ok: true; value: A } | { ok: false; error: Error };
      const settleCall = <A,>(call: Promise<A>): Promise<Settled<A>> => // i18n:allow: Promise types
        call.then(
          (value): Settled<A> => ({ ok: true, value }),
          (error): Settled<A> => ({ ok: false, error: error instanceof Error ? error : new Error(String(error)) }),
        );
      const settle = <A,>(eff: Effect.Effect<A, Error>): Promise<Settled<A>> => settleCall(Effect.runPromise(eff));
      const read = ++libraryReads.current.asked;
      startupScan.current = reason === 'startup' ? read : 0;
      const libraryCall = settle(reason === 'rescan' ? LauncherApi.rescanLibrary() : LauncherApi.getLibrary());
      return Promise.all([
        libraryCall,
        settle(LauncherApi.getProtonVersions()),
        // After the library: listing it starts the plugins, and only a started
        // one says what it offers.
        libraryCall.then(() => settle(LauncherApi.listPlugins())),
        // A missing session snapshot (old backend) shouldn't block the library either.
        settle(LauncherApi.getSessions()),
      ])
        .then(async ([libR, rR, pR, sessR]) => {
          // Read last: a scan can take long, and settings saved meanwhile
          // must not be replaced by older ones. Unreadable saved settings
          // shouldn't block the library.
          const savedR = await settleCall(readSettings());
          const failures: string[] = [];
          const saved: Record<string, GameSettings> = savedR.ok ? savedR.value : {};
          if (!savedR.ok) failures.push(`${t('nav:title.settings')}: ${coreErrMsg((savedR as { ok: false; error: Error }).error)}`);
          if (libR.ok) {
            const lib = (libR as { ok: true; value: Library }).value;
            const g = lib.games;
            showLibrary(read, lib, saved);
            const sources = new Set(g.map((x) => x.source)).size;
            const installed = g.filter((x) => x.is_installed).length;
            // Runner count uses whatever the runners call returned (possibly stale).
            log({
              type: 'scan',
              detail: installed < g.length
                ? t('activity:log.scanOwned', { count: installed, owned: g.length })
                : t('activity:log.scan', { count: installed }),
              meta: t('activity:log.sources', { count: sources }),
            });
            for (const w of lib.warnings) if (!w.refreshing) log({
              type: 'scan',
              detail: w.needs_auth
                ? t('activity:log.warnLoggedOut', { source: w.source })
                : w.unavailable
                  ? t('activity:log.warnUnavailable', { source: w.source })
                  : t('activity:log.warnLibrary', { source: w.source }),
              meta: w.notice ? noticeText(w.notice) : w.message,
            });
          } else {
            failures.push(`${t('nav:title.library')}: ${coreErrMsg((libR as { ok: false; error: Error }).error)}`);
          }
          if (rR.ok) {
            setRunners((rR as { ok: true; value: ProtonVersion[] }).value);
          } else {
            failures.push(`${t('nav:title.runners')}: ${coreErrMsg((rR as { ok: false; error: Error }).error)}`);
          }
          if (pR.ok) {
            setPlugins((pR as { ok: true; value: StorePlugin[] }).value);
            void refreshSocial();
          } else {
            failures.push(`${t('nav:title.plugins')}: ${coreErrMsg((pR as { ok: false; error: Error }).error)}`);
          }
          // Hydrate sessions so a window opened after a launch shows Playing (CORE-1/FE-2).
          const live = sessR.ok ? (sessR as { ok: true; value: SessionEvent[] }).value : [];
          if (live.length > 0) {
            const seeded: Record<string, SessionEvent> = {};
            const now = Date.now();
            for (const e of live) {
              if (isLiveState(e.state)) {
                seeded[e.game_id] = e;
                if (e.state !== 'starting' && sessionStart.current[e.game_id] === undefined) {
                  sessionStart.current[e.game_id] = now;
                }
              }
            }
            setSessions(seeded);
          }
          if (failures.length > 0) {
            const msg = failures.join(' · ');
            setLoadError(msg);
            log({ type: 'scan', detail: t('activity:log.scanErrors'), meta: msg });
            notify(msg, 'err');
          } else {
            setLoadError(null);
            if (reason === 'rescan') notify(t('common:libraryRescanned'));
          }
          // Updates can change store metadata (login, reinstall, a new pin):
          // evict the details cache so the next visit refetches (FE-6). Only
          // the manual rescan says so out loud; an update already notified
          // what changed (the finished job, the pin, the plugin).
          if (reason !== 'startup') invalidateGameDetailsCache();
          setLastScan(Date.now());
        })
        .catch((err) => {
          // Unreachable: every call is guarded. Kept as a safety net.
          const msg = coreErrMsg(err);
          setLoadError(msg);
          notify(msg, 'err');
        })
        .finally(() => {
          startupScan.current = 0;
          setLoaded(true);
          setScanning(false);
        });
    },
    // t is a dep: rescan notices follow a live language switch (the startup
    // scan still runs once: `started` guards it).
    [log, notify, readSettings, refreshSocial, showLibrary, t]
  );

  // The launcher language (issue #39): the shell's OS list behind System,
  // the core's setting for the explicit choice. Applies live, no restart.
  useEffect(() => {
    // A missing or failing settings read keeps English: the language is a
    // preference, never a reason to break startup (or tests with a partial
    // core mock).
    void loadSessionInfo()
      .then(() => {
        try {
          return Effect.runPromise(LauncherApi.getLauncherSettings());
        } catch {
          return null;
        }
      })
      .then(
        (st) => applyLanguage(st?.language ?? ''),
        () => applyLanguage(''),
      )
      // The queue runs before this window opens: what went wrong by then is
      // read once, in the right language; what goes wrong later is sent.
      .then(() => Effect.runPromise(LauncherApi.queueNotice()))
      .then((n) => tellNotice.current(n))
      .catch(() => {});
  }, []);
  const failureTold = useRef(0);
  const tellNotice = useRef((_: Notice) => {});
  tellNotice.current = (n) => {
    const failure = Number(n?.params?.failure ?? 0);
    if (!n?.message || (failure > 0 && failure <= failureTold.current)) return;
    failureTold.current = Math.max(failure, failureTold.current);
    notify(noticeText(n), 'err');
  };
  useEffect(() => onNotice((n) => tellNotice.current(n)), []);

  // The picked theme (issue #93) replaces the one applied from the cache at boot.
  useEffect(() => { void loadTheme(); }, []);

  // StrictMode mounts effects twice in dev; scan only once on startup.
  const started = useRef(false);
  useEffect(() => {
    Effect.runPromise(LauncherApi.getTweaks()).then(setTweaks).catch(() => {});
    // A null list (a Go nil slice over the bridge) reads as none.
    Effect.runPromise(LauncherApi.listCollections()).then((l) => setCollections(l ?? [])).catch(() => {});
  }, []);

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    loadData('startup');
  }, [loadData]);


  type LaunchOp = Effect.Effect<Notice, Error>;
  /** Runs a launch and marks the game as launching until the core answers. Play
   *  itself (no op) first asks which launch entry to start when the game has
   *  several; null when the user cancels there. */
  const trackLaunch = (game: Game, op?: LaunchOp): Promise<Notice | null> => {
    setLaunchingIds((prev) => new Set(prev).add(game.id));
    const run = async () => {
      if (op) return Effect.runPromise(op);
      const chosen = await chooseLaunch(game);
      return chosen && Effect.runPromise(LauncherApi.launchGame(chosen));
    };
    return run().finally(() => setLaunchingIds((prev) => {
      const next = new Set(prev);
      next.delete(game.id);
      return next;
    }));
  };
  const launch = (game: Game, op?: LaunchOp) => {
    if (launchingIds.has(game.id) || sessions[game.id]) return;
    trackLaunch(game, op)
      .then((res) => { if (res !== null) notify(noticeText(res) || t('game:launching', { title: game.title }), 'busy'); })
      .catch((err) => notify(coreErrMsg(err), 'err'));
  };

  // A game invite's Join: the same launch with the join fragment appended.
  // The core parses the raw fragment against the allowlist before anything
  // runs; the UI mirror (lib/invites) only decides the disabled Join.
  const launchWithArgs = (game: Game, kind: string, connect: string, lobbyId: string) =>
    launch(game, LauncherApi.launchWithArgs(game, kind, connect, lobbyId));

  // Join a friend's game from its row: launch with the join args, or open
  // the game page when it isn't installed. Disabled rows explain why.
  const joinFriend = (plugin: string, friend: SocialFriend) => {
    const frag = friendInvite(friend);
    if (!frag) return;
    const decision = joinDecision(frag, friend.game?.id, games);
    if (decision.kind === 'launch') launchWithArgs(decision.game, frag.kind, frag.connect ?? '', frag.lobbyId ?? '');
    else if (decision.kind === 'page') openGame(decision.gameId);
  };
  // Null when Join does something (launch the game, or open its page when
  // it isn't installed); otherwise the disabled reason the row shows.
  const joinFriendReason = (plugin: string, friend: SocialFriend): string | null => {
    const frag = friendInvite(friend);
    if (!frag) return null;
    const title = friend.game?.title ?? '';
    const decision = joinDecision(frag, friend.game?.id, games);
    if (decision.kind === 'disabled') return t(`chat:invite.${decision.reason}`, { title });
    return null;
  };

  const stop = (gameId: string, force: boolean) => {
    Effect.runPromise(force ? LauncherApi.forceStopGame(gameId) : LauncherApi.stopGame(gameId)).catch((err) => notify(coreErrMsg(err), 'err'));
  };

  // Real session state comes from the backend: for Steam games it watches the
  // game process under Steam's reaper, not the short-lived `steam` command.
  const gamesRef = useRef(games);
  gamesRef.current = games;
  useEffect(
    () =>
      onSession((e) => {
        const title = gamesRef.current.find((g) => g.id === e.game_id)?.title ?? e.game_id;
        if (isLiveState(e.state)) {
          setSessionFailures((prev) => { const { [e.game_id]: _, ...rest } = prev; return rest; });
          setSessions((prev) => ({ ...prev, [e.game_id]: e }));
          // A message on a game known to run is news about it, not a start.
          if (e.state === 'running' && !(e.message && sessionStart.current[e.game_id] !== undefined)) {
            sessionStart.current[e.game_id] = Date.now();
            if (!isListDetail) notify(t('game:nowRunning', { title }), 'busy');
            log({ type: 'session', game: e.game_id, detail: t('activity:log.sessionStarted', { title }), meta: e.pid ? t('activity:log.sessionPid', { pid: e.pid }) : undefined, session: { phase: 'started', minutes: 0 } });
          }
          return;
        }
        setSessions((prev) => {
          const { [e.game_id]: _, ...rest } = prev;
          return rest;
        });
        const started = sessionStart.current[e.game_id];
        delete sessionStart.current[e.game_id];
        const minutes = started ? Math.round((Date.now() - started) / 60000) : 0;
        if (e.state === 'failed') {
          setSessionFailures((prev) => ({ ...prev, [e.game_id]: e }));
          notify(t('errors:gameFailed', { title, error: e.message ? codedText(e.message, e.code, e.params) : t('errors:launchFailedText') }), 'err');
          log({ type: 'session', game: e.game_id, detail: t('activity:log.sessionFailed', { title }), meta: e.message?.slice(0, 80), ...(started && { session: { phase: 'failed', minutes } }) });
        } else {
          log({ type: 'session', game: e.game_id, detail: t('activity:log.sessionStopped', { title }), meta: started ? t('activity:log.sessionMinutes', { count: minutes }) : undefined, ...(started && { session: { phase: 'ended', minutes } }) });
        }
      }),
    [log, notify, isListDetail, t]
  );

  // A hidden window can miss nothing (events stay live) but re-checks on
  // focus anyway, so it never shows a stale Play button. Silent: the event
  // stream remains the source of notifications and activity.
  useEffect(() => {
    const onFocus = () => {
      Effect.runPromise(LauncherApi.getSessions())
        .then((live) => {
          const seeded: Record<string, SessionEvent> = {};
          const now = Date.now();
          for (const e of live) {
            if (isLiveState(e.state)) {
              seeded[e.game_id] = e;
              if (e.state !== 'starting' && sessionStart.current[e.game_id] === undefined) {
                sessionStart.current[e.game_id] = now;
              }
            }
          }
          for (const id of Object.keys(sessionStart.current)) {
            if (!(id in seeded)) delete sessionStart.current[id];
          }
          setSessions(seeded);
        })
        .catch(() => {});
    };
    window.addEventListener('focus', onFocus);
    return () => window.removeEventListener('focus', onFocus);
  }, []);

  const saveSettings = (id: string, settings: GameSettings, what = t('activity:log.tweakDefault'), notifySaved = true) => {
    const g = games.find((x) => x.id === id);
    setGames((prev) => prev.map((x) => (x.id === id ? { ...x, settings } : x)));
    if (!g) return Promise.resolve();
    // Returns the write: the settings drawer clears its dirty state only
    // once this resolves, so a failed save keeps its footer.
    const write = Effect.runPromise(LauncherApi.saveGameSettings(id, settings));
    settingsWrites.current = Promise.allSettled([settingsWrites.current, write]);
    return write
      .then(() => {
        if (notifySaved) notify(t('common:settingsSaved'));
        log({ type: 'tweak', game: g.id, detail: t('activity:log.tweakDetail', { what, title: g.title }) });
      })
      .catch((err) => {
        notify(t('errors:notPersisted', { error: coreErrMsg(err) }), 'err');
        log({ type: 'tweak', game: g.id, detail: t('activity:log.tweakDetail', { what, title: g.title }), meta: t('activity:log.tweakSessionOnly') });
        throw err;
      });
  };

  // The game may come from an older render (the undo of a toast): its runner
  // goes on top of the settings the game has now.
  const saveRunner = (game: Game, runner: string, notifySaved?: boolean) => {
    const current = gamesRef.current.find((g) => g.id === game.id) ?? game;
    return saveSettings(game.id, { ...current.settings, runner_id: runner }, undefined, notifySaved);
  };

  // The install queue. A finished install, update, uninstall or move changes
  // the library, so it refreshes it: the backend dropped that source from its
  // cache when the job finished, so the refresh re-lists only it.
  const jobStates = useRef(new Map<string, string>());
  // Automatic updates fail without the user asking: only the first failure of
  // a game toasts, the rest stay in Downloads (issue #209). A success clears
  // it so a later failure is news again.
  const autoFailToasted = useRef(new Set<string>());
  const loadRef = useRef(loadData);
  loadRef.current = loadData;
  // Leaving the embedded store view: what was bought there appears in the
  // library (the backend dropped the source's cached listing, so the update
  // re-lists only it).
  const closeStore = useCallback((pluginId: string) => {
    setView({ name: 'library' });
    Effect.runPromise(LauncherApi.invalidateLibrary(pluginId))
      .then(() => loadRef.current('update'))
      .catch((err) => notify(coreErrMsg(err), 'err'));
  }, [notify]);
  // A store's client started or ended reading its library, or the one the
  // user opened closed: what the core says of that store has changed. Nobody
  // asked for a rescan, so nothing says one ran, and a startup scan goes on; a
  // failed read keeps what is shown.
  useEffect(() => onEvent('client', () => {
    const read = ++libraryReads.current.asked;
    Effect.runPromise(LauncherApi.getLibrary())
      .then(async (lib) => showLibrary(read, lib, await readSettings().catch(() => ({}))))
      .catch(() => {});
  }), [readSettings, showLibrary]);
  useEffect(() => {
    const apply = (list: Job[], initial = false) => {
      setJobs(list);
      let refresh = false;
      for (const j of list) {
        const prev = jobStates.current.get(j.id);
        jobStates.current.set(j.id, j.state);
        if (initial || prev === j.state) continue;
        if (j.state === 'done') {
          refresh = true;
          // Optimistic flip so the game page updates before the refresh
          // round-trip (FE-4); the refresh reconciles afterwards.
          setGames((prev) => optimisticGamesAfterJob(prev, j));
          if (j.auto) autoFailToasted.current.delete(j.game_id);
          const done = t(`downloads:${j.repair ? 'repaired' : JOB_DONE_KEY[j.kind] ?? 'installed'}`, { title: j.title });
          notify(done);
          // Finished installs, updates, uninstalls, verifies, moves and Workshop
          // syncs also arrive on the persisted feed (issue #145): only the rest
          // log here.
          if (!['install', 'update', 'uninstall', 'verify', 'move', 'workshop'].includes(j.kind)) {
            log({ type: 'download', game: j.game_id, detail: done, meta: j.source });
          }
        } else if (j.state === 'failed') {
          const auto = j.auto === true && j.kind === 'update';
          const repeatAuto = auto && autoFailToasted.current.has(j.game_id);
          if (auto) autoFailToasted.current.add(j.game_id);
          if (!repeatAuto) {
            notify(t('downloads:jobFailed', { title: j.title, error: localizedJob(j).error ?? t(`downloads:actionFailed.${j.kind}`) }), 'err');
          }
          log({ type: 'download', game: j.game_id, detail: t('activity:log.jobFailed', { kind: t(jobKindKey(j.kind)), title: j.title }), meta: j.error });
        }
      }
      if (refresh) loadRef.current('update');
    };
    Effect.runPromise(LauncherApi.listJobs()).then((l) => apply(l, true)).catch(() => {});
    return onJobs((l) => apply(l));
  }, [log, notify]);

  // A silent library read: no rescan notice and no details-cache eviction.
  // Only the fields `merge` names are taken from the fresh read. A failed read
  // keeps what is shown; the next rescan reconciles it. Reads go through the
  // backend cache, so asks that come while one is out share the next single
  // read instead of each starting their own.
  const quietRead = useRef<{ running: boolean; waiting: Set<(prev: Game[], fresh: Game[]) => Game[]> }>({ running: false, waiting: new Set() });
  const refreshLibraryQuietly = useCallback((merge: (prev: Game[], fresh: Game[]) => Game[]) => {
    const q = quietRead.current;
    q.waiting.add(merge);
    if (q.running) return;
    const read = () => {
      const merges = [...q.waiting];
      q.waiting.clear();
      q.running = true;
      const done = () => {
        q.running = false;
        if (q.waiting.size > 0) read();
      };
      Effect.runPromise(LauncherApi.getLibrary()).then(
        (lib) => {
          setGames((prev) => merges.reduce((acc, m) => m(acc, lib.games), prev));
          done();
        },
        done,
      );
    };
    read();
  }, []);

  // A session ended: its game comes with the event, for no store to be listed
  // again. Or a plugin's playtime report changed library values (protocol 1.7).
  useEffect(() => onPlaytime((game) => {
    if (game) setGames((prev) => mergePlaytime(prev, [game]));
    else refreshLibraryQuietly(mergePlaytime);
  }), [refreshLibraryQuietly]);

  // A save conflict appeared or was settled after the last scan (issue #144):
  // any event carrying a conflict status flags the game — a launch prompt,
  // the post-exit push failing, or a "check now" — and only a push or a
  // non-conflict status clears it again. A canceled resolve settles nothing.
  useEffect(() => onCloud((e) => setGames((prev) => mergeCloudEvent(prev, e))), []);

  // The background artwork lookup (issue #36) applied art to a sideloaded
  // game: take the new art from a quiet read, like a manual customization.
  // Attention signals (issue #144) merge the same way: a reset clears its
  // card when the core's library event lands.
  useEffect(() => onLibrary(() => refreshLibraryQuietly((prev, fresh) => mergeAttentionSignals(mergeCustomization(prev, fresh), fresh))), [refreshLibraryQuietly]);

  const runJob = (kind: 'install' | 'update' | 'uninstall', game: Game) => {
    const op = kind === 'install' ? LauncherApi.installGame : kind === 'update' ? LauncherApi.updateGame : LauncherApi.uninstallGame;
    const queue = kind === 'uninstall' ? Promise.resolve(true) : ensureTerms(game);
    queue
      .then((ok) => ok && Effect.runPromise(op(game))
        .then(() => notify(t('downloads:queued', { action: t(`downloads:action.${kind}`), title: game.title }), 'busy')))
      .catch((err) => {
        const action = loginActionFor(err, game.source, t('gameOps:install.logIn'));
        if (action) toastNotify.error(coreErrMsg(err), { action });
        else notify(coreErrMsg(err), 'err');
      });
  };

  const jobAction = (action: 'cancel' | 'retry' | 'pause' | 'resume' | 'discard', id: string) => {
    const call =
      action === 'cancel' ? LauncherApi.cancelJob
      : action === 'retry' ? LauncherApi.retryJob
      : action === 'pause' ? LauncherApi.pauseJob
      : action === 'resume' ? LauncherApi.resumeJob
      : LauncherApi.discardJob;
    Effect.runPromise(call(id)).catch((err) => {
      // Retry and Resume (of a canceled job) both re-run the terms gate.
      const job = action === 'retry' || action === 'resume' ? jobs.find((j) => j.id === id) : undefined;
      const login = job?.source ? loginActionFor(err, job.source, t('gameOps:install.logIn')) : null;
      if (login) {
        toastNotify.error(coreErrMsg(err), { action: login });
        return;
      }
      // A retry refused for unaccepted terms offers the terms dialog itself,
      // and runs the same action again once the user accepts.
      const game = job ? games.find((g) => g.id === job.game_id) : undefined;
      const review = game ? acceptTermsActionFor(err, t('gameOps:install.reviewTerms'), () => {
        void ensureTerms(game)
          .then((ok) => { if (ok) jobAction(action, id); })
          .catch((e2) => notify(coreErrMsg(e2), 'err'));
      }) : null;
      if (review) toastNotify.error(coreErrMsg(err), { action: review });
      else notify(coreErrMsg(err), 'err');
    });
  };

  const allowFolder = (game: Game, folder: string) => {
    Effect.runPromise(LauncherApi.allowGameFolder(game.source, folder))
      .then(() => {
        notify(t('game:folderAllowed', { folder }));
        loadData('update');
      })
      .catch((err) => notify(coreErrMsg(err), 'err'));
  };

  // Resetting a damaged Wine prefix (issue #144): the row confirmed first.
  // The core moves the old prefix aside and emits a library event, whose
  // quiet read clears the card; the toast names the backup.
  const resetPrefix = (game: Game) => {
    Effect.runPromise(LauncherApi.resetPrefix(game.id))
      .then((res) => notify(res.backup
        ? t('fixes:atlas.resetDone', { title: game.title, backup: res.backup })
        : t('fixes:atlas.resetDoneFresh', { title: game.title })))
      .catch((err) => notify(coreErrMsg(err), 'err'));
  };

  // The runner "auto" resolves to (issue #146): which runner every game left on
  // Automatic runs. "" goes back to the automatic pick, whose runner only the
  // core knows, so the list comes back from it.
  const setDefaultRunner = (id: string) => {
    Effect.runPromise(LauncherApi.setDefaultRunner(id))
      .then(async () => {
        if (!id) {
          setRunners((await Effect.runPromise(LauncherApi.getProtonVersions())) ?? []);
          notify(t('runners:defaultAutomatic'));
          return;
        }
        setRunners((prev) => prev.map((r) => ({ ...r, is_default: r.id === id })));
        notify(t('runners:defaultSaved', { runner: runners.find((r) => r.id === id)?.name ?? id }));
      })
      .catch((err) => notify(coreErrMsg(err), 'err'));
  };

  // Adding is all-or-nothing: the modal stays open until the returned promise
  // settles. The game only joins the library once its advanced options are
  // saved too; a failed options save removes the new game again and the error
  // surfaces in the modal.
  const addGame = (title: string, executable: string, opts?: AddGameOptions) => {
    return addGameFlow(
      {
        addCustomGame: (t, e) => Effect.runPromise(LauncherApi.addCustomGame(t, e)),
        saveGameSettings: (id, s) => Effect.runPromise(LauncherApi.saveGameSettings(id, s)),
        removeCustomGame: (id) => Effect.runPromise(LauncherApi.removeCustomGame(id)),
        setCustomGameYear: (id, y) => Effect.runPromise(LauncherApi.setCustomGameYear(id, y)),
      },
      title,
      executable,
      opts,
    ).then(({ game }) => {
      // Sideloaded games lead the library, like before, with their saved settings.
      // The add lands on the persisted feed (issue #145), so no row here.
      setGames((prev) => [game, ...prev.filter((x) => x.id !== game.id)]);
      notify(t('game:added', { title }));
    });
  };

  // Forgetting a sideloaded game: library only drops it at once (files stay
  // on disk); with a delete flag the backend queues a removal job instead.
  // A running game can't leave the library until it stops, or it could no
  // longer be stopped from the launcher. Leaving the page only happens when
  // the user is still on this game's page: a navigation meanwhile wins.
  const removeGame = (game: Game, opts: RemoveOptions) => {
    if (sessions[game.id] || launchingIds.has(game.id)) {
      notify(t('game:stopBeforeRemove', { title: game.title }), 'err');
      return;
    }
    if (!opts.delete_prefix && !opts.delete_files) {
      Effect.runPromise(LauncherApi.removeCustomGame(game.id))
        .then(() => {
          setGames((prev) => prev.filter((x) => x.id !== game.id));
          invalidateGameDetailsCache(game.id);
          setView((v) => (v.name === 'game' && v.id === game.id ? { name: v.from } : v));
          notify(t('game:removed', { title: game.title }));
          log({ type: 'remove', game: game.id, detail: t('activity:log.removed', { title: game.title }), meta: game.install_dir || undefined });
        })
        .catch((err) => notify(coreErrMsg(err), 'err'));
      return;
    }
    Effect.runPromise(LauncherApi.removeGame(game.id, opts))
      .then(() => {
        notify(t('downloads:queued', { action: t('downloads:action.remove'), title: game.title }), 'busy');
      })
      .catch((err) => notify(coreErrMsg(err), 'err'));
  };

  const installedGames = useMemo(() => games.filter((g) => g.is_installed), [games]);
  // Installed games by store: the sidebar's and topbar's Sources rows, next to
  // their installed Library count. The library bar also takes every game's.
  const storeCounts = useMemo(() => countByStore(installedGames), [installedGames]);
  const ownedStoreCounts = useMemo(() => countByStore(games), [games]);
  const activeJobs = useMemo(
    () => jobs.filter((j) => j.state === 'queued' || j.state === 'running' || j.state === 'paused'),
    [jobs],
  );
  const jobFor = (id: string) => gameJob(jobs, id);
  // Sessions with their game titles (issue #156): one memoised map, so the
  // shell, footer, dashboard and palette don't each rebuild it per render.
  const sessionsWithTitles = useMemo(
    () => Object.values(sessions).map((e) => ({ ...e, title: games.find((g) => g.id === e.game_id)?.title ?? e.game_id })),
    [sessions, games],
  );
  const sessionStartedAt = useMemo(() => ({ ...sessionStart.current }), [sessions]);

  const collectionTotals = useMemo(() => collectionCounts(collections, games, Math.floor(Date.now() / 1000)), [collections, games]);
  // Manual collections remember each game's title (issue #77), so a game that
  // leaves the library still has a name. Titles are sent only when out of date.
  useEffect(() => {
    const stale = staleTitles(collections, games);
    if (Object.keys(stale).length === 0) return;
    Effect.runPromise(LauncherApi.rememberCollectionTitles(stale)).then((l) => setCollections(l ?? [])).catch(() => {});
  }, [collections, games]);
  const socialLabels = useMemo(() => Object.fromEntries(plugins.map((p) => [p.id, p.name])), [plugins]);
  // Enabled plugins that declare a storefront: the sidebar's Store section
  // and the embedded store view (issue #17).
  const storePlugins = useMemo(
    () => plugins.filter((p) => p.status === 'ready' && p.storefront_url).sort((a, b) => a.name.localeCompare(b.name)),
    [plugins],
  );
  // Plugin logos by store (and id) for the sidebar Sources rows: the store's
  // own plugin first, so a branded row never takes another plugin's mark.
  const sourceLogos = useMemo(() => {
    const logos: Record<string, string> = {};
    const sorted = [...plugins].sort((a, b) => (a.store === a.id ? 0 : 1) - (b.store === b.id ? 0 : 1));
    for (const p of sorted) {
      if (!p.icon_url) continue;
      logos[p.store] ??= p.icon_url;
      logos[p.id] ??= p.icon_url;
    }
    return logos;
  }, [plugins]);
  // Conversations with friends (chat capability): unread badges, the open chat, alerts.
  const chat = useChat(social, notify, socialLabels);
  // The running game's title, if any (the Atlas MeCard's "Playing" line).
  const playingTitle = useMemo(() => {
    const first = Object.values(sessions)[0];
    if (!first) return null;
    return games.find((g) => g.id === first.game_id)?.title ?? first.game_id;
  }, [sessions, games]);
  // Redeem is one entry for every ready store that offers it (none: no entry).
  const redeemStores = useMemo(() => plugins.filter((p) => p.status === 'ready' && offers(p, 'redeem')), [plugins]);
  const libraryIds = useMemo(() => new Set(games.map((g) => g.id)), [games]);

  // Stable, so the library's memoized cards are not re-rendered by every App update.
  const openGame = useCallback(
    (id: string) =>
      setView((v) =>
        // Opening the game already shown keeps its back target.
        v.name === 'game' && v.id === id
          ? v
          : { name: 'game', id, from: v.name === 'library' || v.name === 'fixes' ? v.name : 'dashboard' },
      ),
    [],
  );
  // Game invites (protocol 1.24): each new one toasts with a Join action.
  useInviteToasts(social, games, launchWithArgs, openGame, notify);
  // The Settings entry (the shell's and the palette's): the theme's presentation
  // decides whether Settings replaces the view or opens over it.
  const openSettings = useCallback(() => {
    setSettingsReturnView(view);
    if (settingsPresentation === 'page') setView({ name: 'settings' });
    else setSettingsOpen(true);
  }, [settingsPresentation, view]);
  // Game settings asked for from the palette (issue #124): open the game page
  // on that tab, as the page's own Settings button does.
  const [gameSettingsTab, setGameSettingsTab] = useState<{ gameId: string; tab: GameSettingsTab } | null>(null);
  const openGameSettings = useCallback(
    (id: string) => {
      openGame(id);
      setGameSettingsTab({ gameId: id, tab: 'general' });
    },
    [openGame],
  );
  // Closing the friends modal ends any conversation in it: the chat only shows inside the modal.
  const closeFriends = () => { chat.close(); setFriendsOpen(false); };
  // A clicked desktop notification opens its conversation here (issue #12):
  // the chat only shows inside the modal, so the modal opens with it.
  useEffect(() => { if (chat.target) setFriendsOpen(true); }, [chat.target]);

  // Atlas list-detail (issue #126): the library is the list plus the stage.
  // The staged game in the library list-detail (for the game tone and the
  // palette's actions): tracked whenever the stage shows, whatever opened
  // it. Opening a game from the palette or dashboard lands on the stage,
  // and clicking another row re-stages, so both follow the staged game.
  const [stagedGameId, setStagedGameId] = useState<string | null>(null);
  // The last game opened or staged, so the Atlas grid can outline it.
  const [lastGameId, setLastGameId] = useState<string | null>(null);
  const routedGameId = view.name === 'game' ? view.id : null;
  useEffect(() => { if (routedGameId) setLastGameId(routedGameId); }, [routedGameId]);
  useEffect(() => { if (stagedGameId) setLastGameId(stagedGameId); }, [stagedGameId]);
  const stagedGame = isListDetail ? games.find((g) => g.id === stagedGameId) ?? undefined : undefined;
  const gameViewGame = view.name === 'game' ? games.find((g) => g.id === view.id) : undefined;
  // Covers and table open the full game page, so the routed id wins there;
  // only the list's stage follows the staged game.
  const stageShowsGame = isListDetail && !(view.name === 'game' && atlasView !== 'list');
  const currentGame = stageShowsGame ? (stagedGame ?? gameViewGame) : gameViewGame;
  // The hero art the game page actually shows (the details hero once it
  // loads): the tone samples that, falling back to the library chain.
  const [heroArt, setHeroArt] = useState<string | null>(null);
  const [installIntentId, setInstallIntentId] = useState<string | null>(null);
  const currentGameId = currentGame?.id;
  useEffect(() => { setHeroArt(null); }, [currentGameId]);
  // The game's colour (issue #123), applied here so it also works where the
  // theme shows no switch (the /22 switch lives in Settings > Appearance,
  // #134; the shell takes no tone prop).
  // The game's colour is applied as a side effect; the /22 switch for it
  // lives in Settings > Appearance (#134).
  const gameToneActive = view.name === 'game' || (isListDetail && atlasView === 'list' && view.name === 'library');
  useGameTone(gameToneActive && currentGame ? (heroArt ?? heroImages(currentGame)[0]) : undefined, gameToneActive);

  // One game page for the game view and the list-detail stage (issues #126,
  // #127): the same props, so the stage renders the game page for the
  // selected game with the real data and APIs.
  const renderGamePage = (game: Game, from: 'dashboard' | 'library' | 'fixes', hideBack = false) => (
    <GamePage
      game={game}
      installIntent={installIntentId === game.id}
      onInstallIntentHandled={() => setInstallIntentId(null)}
      runners={runners}
      activity={allActivity}
      backLabel={t(`nav:${from}`)}
      onBack={() => setView({ name: from } as View)}
      hideBack={hideBack}
      onHeroArt={setHeroArt}
      onTuneSaved={(st) => {
        // The flyout wrote it itself: a settings read that is out starts over.
        settingsWrites.current = Promise.resolve();
        setGames((prev) => prev.map((x) => (x.id === game.id ? { ...x, settings: st } : x)));
      }}
      onStop={() => stop(game.id, false)}
      onForceStop={() => stop(game.id, true)}
      launching={launchingIds.has(game.id)}
      onLaunch={() => trackLaunch(game)}
      session={sessions[game.id] ?? sessionFailures[game.id]}
      sessionStartedAt={sessionStartedAt[game.id]}
      refreshing={scanning}
      tweaks={tweaks}
      // saveSettings rethrows after its toast so the settings drawer can
      // keep its dirty state; the tweak switch has no such state, so a
      // failed tweak save must not leave an unhandled rejection here.
      onChangeSettings={(st, what) => { void saveSettings(game.id, st, what).catch(() => {}); }}
      onSaveSettings={(st) => saveSettings(game.id, st)}
      onCustomized={() => {
        refreshLibraryQuietly(mergeCustomization);
        refreshSettings();
      }}
      plugin={plugins.find((x) => x.id === game.source)}
      sourceLogos={sourceLogos}
      job={jobFor(game.id)}
      jobs={jobs}
      onJob={(kind) => runJob(kind, game)}
      onJobAction={jobAction}
      onSyncWorkshop={() => {
        Effect.runPromise(LauncherApi.syncGameWorkshop(game))
          .then(() => notify(t('downloads:queued', { action: t('downloads:action.workshop'), title: game.title }), 'busy'))
          .catch((err) => notify(coreErrMsg(err), 'err'));
      }}
      onAllowFolder={(folder) => allowFolder(game, folder)}
      onNavigate={setView}
      onNotify={notify}
      onVersionsChanged={() => loadData('update')}
      onCopyChanged={() => refreshLibraryQuietly(mergeCopies)}
      onRemove={(opts) => removeGame(game, opts)}
      collections={collections}
      onManageCollections={(gameId) => setCollectionsDialog({ gameId })}
      openSettingsTab={gameSettingsTab?.gameId === game.id ? gameSettingsTab.tab : undefined}
      onSettingsOpened={() => setGameSettingsTab(null)}
    />
  );

  // The list-detail library (issue #126): the list plus the stage. Opening a
  // game from elsewhere (palette, dashboard) lands here with that game
  // selected, through the game view below. The /22 library bar shares the
  // filters with the list (issues #135, #157): one reset clears them all,
  // wherever the empty state lives.
  const resetLibraryFilters = useCallback(() => {
    resetFilterState();
    setOwnership('owned');
    if (view.name !== 'library') setView({ name: 'library' });
    else setView({ name: 'library', collection: undefined });
  }, [resetFilterState, setOwnership, setView, view.name]);

  const renderListDetail = (initialSelectedId?: string | null) => (
    <LibraryListDetail
      games={games}
      ownership={ownership}
      source={source}
      storeSelection={shellNavigation === 'sourcebar' ? selectedStores : undefined}
      collection={view.name === 'library' ? view.collection : undefined}
      collections={collections}
      onPlay={(id) => {
        const g = games.find((x) => x.id === id);
        if (g) launch(g);
      }}
      renderStage={(g) => renderGamePage(g, view.name === 'game' && view.from ? view.from : 'library', true)}
      initialSelectedId={initialSelectedId}
      onStageChange={setStagedGameId}
      tierValue={atlasTier}
      onTierChange={setAtlasTier}
      statusValue={atlasStatus}
      onStatusChange={setAtlasStatus}
      lendingValue={atlasLending}
      onLendingChange={setAtlasLending}
      queryValue={search}
      onQueryChange={setSearch}
      warnings={warnings}
      pluginName={(id) => socialLabels[id] ?? id}
      onOpenPlugins={() => setView({ name: 'plugins' })}
      jobs={jobs}
      onManageCollections={(id) => setCollectionsDialog({ gameId: id })}
      onOpenSettings={openGameSettings}
      onInstall={(g) => runJob('install', g)}
      sessions={sessions}
      onResetFilters={resetLibraryFilters}
    />
  );

  const renderView = () => {
    if (!loaded) return <LibrarySkeleton />;
    if (loadError && games.length === 0 && (view.name === 'dashboard' || view.name === 'library')) {
      return (
        <div className="p-7">
          <EmptyState
            label={t('nav:backendUnreachable')}
            action={<Button variant="primary" size="sm" onClick={() => loadData('rescan')}>{t('common:retry')}</Button>}
          >
            {loadError}
          </EmptyState>
        </div>
      );
    }
    switch (view.name) {
      case 'dashboard':
        return (
          <Dashboard
            games={installedGames}
            allGames={games}
            ownedCount={games.length}
            runners={runners}
            activity={allActivity}
            social={social}
            sourceLogos={sourceLogos}
            onOpenFriends={() => setFriendsOpen(true)}
            dismissedHero={dismissedHero}
            onDismissHero={(ids) => setDismissedHero((prev) => new Set([...prev, ...ids]))}
            onOpenGame={openGame}
            onNavigate={setView}
            jobs={jobs}
            sessions={sessions}
            sessionStartedAt={sessionStartedAt}
            onPlay={(id) => {
              const g = games.find((x) => x.id === id);
              if (g) launch(g);
            }}
            onInstall={(g) => { setInstallIntentId(g.id); openGame(g.id); }}
            onStop={(id) => stop(id, false)}
            onForceStop={(id) => stop(id, true)}
            onJobAction={jobAction}
            onJob={(kind, game) => runJob(kind, game)}
            onRetryJob={(id) => jobAction('retry', id)}
            onAllowFolder={(game) => allowFolder(game, game.install_dir)}
            onResetPrefix={resetPrefix}
            onSaveSettings={saveRunner}
          />
        );
      case 'library':
        // Atlas list-detail is the list plus the stage; the /22 grid and
        // table are the Atlas lib-full page (issue #136). Other themes keep
        // the classic LibraryView grid.
        if (isListDetail && atlasView !== 'list') {
          return (
            <AtlasLibraryPage
              games={games}
              currentId={lastGameId}
              ownership={ownership}
              source={source}
              storeSelection={shellNavigation === 'sourcebar' ? selectedStores : undefined}
              collection={view.name === 'library' ? view.collection : undefined}
              collections={collections}
              tier={atlasTier}
              onTier={setAtlasTier}
              status={atlasStatus}
              onStatus={setAtlasStatus}
              lending={atlasLending}
              onLending={setAtlasLending}
              query={search}
              onQuery={setSearch}
              warnings={warnings}
              pluginName={(id) => socialLabels[id] ?? id}
              onOpenPlugins={() => setView({ name: 'plugins' })}
              jobs={activeJobs}
              sessions={sessions}
              activity={allActivity}
              sourceLogos={sourceLogos}
              view={atlasView}
              onViewChange={persistAtlasView}
              lastScan={lastScan}
              onOpen={openGame}
              onPlay={(id) => {
                const g = games.find((x) => x.id === id);
                if (g) launch(g);
              }}
              onInstall={(g) => runJob('install', g)}
              onOpenSettings={openGameSettings}
              onManageCollections={(gameId) => setCollectionsDialog({ gameId })}
              onResetFilters={resetLibraryFilters}
            />
          );
        }
        if (isListDetail && atlasView === 'list') return renderListDetail();
        return (
          <LibraryView
            games={games}
            runners={runners}
            activity={allActivity}
            search={search}
            onSearch={setSearch}
            source={source}
            onSource={setSource}
            storeSelection={shellNavigation === 'sourcebar' ? selectedStores : undefined}
            mode={isListDetail && atlasView === 'table' ? 'table' : libraryMode}
            onMode={setLibraryMode}
            ownership={ownership}
            onOwnership={setOwnership}
            collection={view.name === 'library' ? view.collection : undefined}
            onCollection={(id) => setView({ name: 'library', collection: id })}
            collections={collections}
            onManageCollections={(gameId) => setCollectionsDialog({ gameId })}
            warnings={warnings}
            plugins={plugins}
            sourceLogos={sourceLogos}
            jobs={activeJobs}
            lastScan={lastScan}
            onOpenGame={openGame}
            onAddGame={() => setAddOpen(true)}
            onNavigate={setView}
          />
        );
      case 'game':
        // Atlas list-detail shows the list with that game selected on the stage.
        if (isListDetail && atlasView === 'list') {
          const selected = games.find((g) => g.id === view.id);
          if (!selected) {
            return (
              <div className="p-7"><EmptyState label={t('nav:notFound')}>{t('nav:goneDetail')}</EmptyState></div>
            );
          }
          return renderListDetail(view.id);
        }
        return currentGame ? (
          renderGamePage(currentGame, view.from)
        ) : (
          <div className="p-7"><EmptyState label={t('nav:notFound')}>{t('nav:goneDetail')}</EmptyState></div>
        );
      case 'activity':
        return <ActivityView events={allActivity} games={games} onOpenGame={openGame} />;
      case 'fixes':
        return <FixesView games={games} jobs={jobs} runners={runners} onOpenGame={openGame} onJobAction={jobAction} onJob={(kind, game) => runJob(kind, game)} onAllowFolder={(game) => allowFolder(game, game.install_dir)} onResetPrefix={resetPrefix} onSaveSettings={saveRunner} onOpenRunners={() => setView({ name: 'runners' })} />;
      case 'runners':
        return (
          <SystemView
            runners={runners}
            games={installedGames}
            onRefresh={() => loadData('rescan')}
            scanning={scanning}
            onDefaultRunner={setDefaultRunner}
            jobs={jobs}
            onNotify={notify}
          />
        );
      case 'plugins':
        return (
          <PluginsView
            plugins={plugins}
            games={games}
            warnings={warnings}
            onPlugins={onPluginsChanged}
            onLibraryChanged={() => loadData('update')}
            onNotify={notify}
            loginRequestId={loginRequestId}
            onLoginOpened={() => setLoginRequestId(null)}
          />
        );
      case 'storage':
        return (
          <StorageView
            games={games}
            jobs={jobs}
            onNotify={notify}
            onRemove={removeGame}
            onUninstall={(game) => runJob('uninstall', game)}
          />
        );
      case 'downloads':
        return (
          <DownloadsView
            jobs={jobs}
            games={games}
            onAction={jobAction}
            onPauseAll={() => { Effect.runPromise(LauncherApi.pauseAllJobs()).catch((err) => notify(coreErrMsg(err), 'err')); }}
            onResumeAll={() => { Effect.runPromise(LauncherApi.resumeAllJobs()).catch((err) => notify(coreErrMsg(err), 'err')); }}
            onClear={() => {
              // Optimistic clear so the button feels instant even when the
              // next jobs event is slow (FE-9); reconcile afterwards.
              setJobs((prev) => withoutFinishedJobs(prev));
              Effect.runPromise(LauncherApi.clearFinishedJobs())
                .then(() => Effect.runPromise(LauncherApi.listJobs()).then(setJobs).catch(() => {}))
                .catch((err) => {
                  notify(coreErrMsg(err), 'err');
                  Effect.runPromise(LauncherApi.listJobs()).then(setJobs).catch(() => {});
                });
            }}
            onOpenGame={(id) => games.some((g) => g.id === id) && openGame(id)}
          />
        );
      case 'settings':
        return settingsPresentation === 'page' ? <LauncherSettingsView onNotify={notify} plugins={plugins} onGameSettingsChanged={refreshSettings} /> : null;
      case 'store': {
        const plugin = storePlugins.find((x) => x.id === view.plugin);
        if (!plugin) {
          return (
            <div className="p-7">
              <EmptyState label={t('store:unavailable')}>{t('store:unavailableDetail')}</EmptyState>
            </div>
          );
        }
        // The storefronts list above the embedded view is its own
        // presentation (issue #156), not the shell.
        if (isStorefronts) {
          return (
            <StoresPage
              plugins={storePlugins}
              selected={plugin}
              onSelect={(id) => setView({ name: 'store', plugin: id })}
              canRedeem={redeemStores.length > 0}
              onRedeem={() => setRedeemOpen(true)}
              initialUrl={view.url}
              onClose={() => closeStore(plugin.id)}
              onNotify={notify}
            />
          );
        }
        return (
          <StoreView
            plugin={plugin}
            initialUrl={view.url}
            onClose={() => closeStore(plugin.id)}
            onNotify={notify}
          />
        );
      }
    }
  };

  // Atlas parity (issue #132): the list and stage scroll inside themselves,
  // so App's main clips only on the list-detail library/game views;
  // every other view scrolls like warm. The Atlas grid/table scroll too.
  const listDetailActive = isListDetail && atlasView === 'list' && (view.name === 'library' || view.name === 'game');
  const isSourcebar = shellNavigation === 'sourcebar';
  // Page presentations (issue #156): friends and store pick their own
  // presentation without the shell. Built-ins keep Atlas paired
  // (sourcebar + panel + storefronts) and warm/cool/slate paired
  // (sidebar/topbar + modal + embedded), so no visible change.
  const friendsPresentation = useVariant('friends.presentation');
  const isFriendsPanel = friendsPresentation === 'panel';
  const storePresentation = useVariant('store.presentation');
  const isStorefronts = storePresentation === 'storefronts';
  const fixesPresentation = useVariant('fixes.presentation');
  const hasBorrowed = useMemo(() => games.some((g) => g.shared_by != null), [games]);
  const chatTarget = chat.target;
  const chatFriend = chatTarget ? social.find((v) => v.plugin === chatTarget.plugin)?.friends.find((f) => f.id === chatTarget.friendId) : undefined;
  const chatPlugin = chatTarget ? plugins.find((x) => x.id === chatTarget.plugin) : undefined;
  const chatPanel = chatTarget && (
    isFriendsPanel ? (
      <AtlasChatView
        view={chat.conversation}
        friend={chatFriend}
        friendName={chatFriend?.name ?? friendNameOf(social, chatTarget.plugin, chatTarget.friendId)}
        plugin={chatTarget.plugin}
        logoUrl={sourceLogos[chatTarget.plugin]}
        storeName={socialLabels[chatTarget.plugin] ?? chatTarget.plugin}
        canChat={chatPlugin ? offers(chatPlugin, 'chat') : true}
        inLibrary={(id) => libraryIds.has(id)}
        onOpenGame={(id) => { closeFriends(); openGame(id); }}
        chatAlerts={chat.alerts}
        onSetChatAlerts={chat.setAlerts}
        error={chat.error}
        onLoadOlder={chat.loadOlder}
        onSend={chat.send}
        onResend={chat.resend}
        onBack={chat.close}
      />
    ) : (
      <ChatPanel
        view={chat.conversation}
        friendName={friendNameOf(social, chatTarget.plugin, chatTarget.friendId)}
        storeName={socialLabels[chatTarget.plugin] ?? chatTarget.plugin}
        error={chat.error}
        onLoadOlder={chat.loadOlder}
        onSend={chat.send}
        onResend={chat.resend}
        onBack={chat.close}
        onClose={closeFriends}
      />
    )
  );

  return (
    <TooltipProvider delayDuration={300}>
    <div className={cx('flex h-screen overflow-hidden text-text', view.name === 'game' ? 'app-wash-game' : 'app-wash', (shellNavigation === 'topbar' || shellNavigation === 'sourcebar') && 'flex-col', isSourcebar && 'text-[13.5px]')}>
      <Shell
        view={view}
        onNavigate={setView}
        onSettingsOpen={openSettings}
        search={search}
        onSearch={setSearch}
        storeCounts={storeCounts}
        ownedStoreCounts={ownedStoreCounts}
        plugins={plugins}
        onPickSource={(s) => { setSource(s); setSelectedStores(s === 'all' ? [] : [s]); setView({ name: 'library' }); }}
        sourceLogos={sourceLogos}
        gameCount={installedGames.length}
        loading={!loaded}
        downloadCount={activeJobs.length}
        authNeeded={warnings.some((w) => w.needs_auth) || plugins.some((x) => x.status === 'unapproved' || x.status === 'changed')}
        fixCount={fixesPresentation === 'cards' ? attentionIssues(games, jobs, runners).length : games.filter(needsAttention).length}
        runnerCount={runners.length}
        lastScan={lastScan}
        sessions={sessionsWithTitles}
        onStop={(id) => stop(id, false)}
        friends={social}
        friendLabels={socialLabels}
        onOpenFriends={() => setFriendsOpen((v) => !v)}
        friendsOpen={friendsOpen}
        onAddGame={() => setAddOpen(true)}
        tier={atlasTier}
        onTier={setAtlasTier}
        statusFilter={atlasStatus}
        onStatusFilter={setAtlasStatus}
        lending={atlasLending}
        onLending={setAtlasLending}
        hasBorrowed={hasBorrowed}
        filterGames={games}
        atlasView={atlasView}
        onAtlasView={persistAtlasView}
        canRedeem={redeemStores.length > 0}
        onRedeem={() => setRedeemOpen(true)}
        friendsUnread={chat.unread}
        stores={storePlugins}
        activeStore={view.name === 'store' ? view.plugin : null}
        onOpenStore={(id) => setView({ name: 'store', plugin: id })}
        collections={collections}
        collectionCounts={collectionTotals}
        onOpenCollection={(id) => setView({ name: 'library', collection: id })}
        onManageCollections={() => setCollectionsDialog({})}
        onNewCollection={() => setCollectionsDialog({ mode: 'new' })}
        ownership={ownership}
        onOwnership={setOwnership}
        ownedCount={games.length}
        storeSelection={selectedStores}
        onSelectStores={(s) => { setSelectedStores(s); setSource(s.length === 1 ? s[0] : 'all'); }}
        jobs={activeJobs}
        sessionStartedAt={sessionStartedAt}
      />
      {settingsPresentation !== 'page' && settingsOpen && (
        <Modal label={t('nav:title.settings')} presentation={settingsPresentation === 'sheet' ? 'sheet' : 'dialog'} size="xl" className="h-[min(52rem,100%)]" onClose={() => setSettingsOpen(false)}>
          <button type="button" aria-label={t('common:close')} onClick={() => setSettingsOpen(false)} className="absolute right-5 top-5 z-10 rounded-lg p-2 text-text-muted hover:bg-surface-strong focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus"><X aria-hidden className="h-4 w-4" /></button>
          <LauncherSettingsView onNotify={notify} plugins={plugins} onGameSettingsChanged={refreshSettings} />
        </Modal>
      )}

      {/* The friends panel sits beside the stage (issue #156: friends
          presentation, not the shell); other themes keep main alone and
          use the modal below. */}
      {isFriendsPanel ? (
        <div className="flex min-h-0 flex-1">
          <main ref={main} data-scroll-root className={cx('min-h-0 min-w-0 flex-1', listDetailActive ? 'overflow-hidden' : 'overflow-y-auto overflow-x-hidden', !listDetailActive && view.name !== 'store' && '[scrollbar-gutter:stable]')}>
            {renderView()}
          </main>
          {friendsOpen && (
            <AtlasFriendsPanel
              views={social}
              labels={socialLabels}
              plugins={plugins}
              inLibrary={(id) => libraryIds.has(id)}
              onClose={closeFriends}
              onSetEnabled={(plugin, enabled) =>
                Effect.runPromise(LauncherApi.setSocialEnabled(plugin, enabled)).then(refreshSocial).catch((err) => notify(coreErrMsg(err), 'err'))}
              onSetStatus={(plugin, state: SocialStatus) =>
                Effect.runPromise(LauncherApi.setSocialStatus(plugin, state)).catch((err) => notify(coreErrMsg(err), 'err'))}
              onSetPlaying={(plugin, show) =>
                Effect.runPromise(LauncherApi.setSocialPlaying(plugin, show)).then(refreshSocial).catch((err) => notify(coreErrMsg(err), 'err'))}
              onReconnect={(plugin) =>
                Effect.runPromise(LauncherApi.restartSocial(plugin)).then(refreshSocial).catch((err) => notify(coreErrMsg(err), 'err'))}
              onOpenGame={(id) => { closeFriends(); openGame(id); }}
              onJoin={joinFriend}
              joinReason={joinFriendReason}
              unreadOf={chat.unreadOf}
              onOpenChat={(plugin, friend) => chat.open(plugin, friend.id)}
              chat={chatPanel}
              onBackFromChat={chat.close}
              chatAlerts={chat.alerts}
              onSetChatAlerts={chat.setAlerts}
              conversations={chat.conversations}
              chatTarget={chat.target}
              playingTitle={playingTitle}
            />
          )}
        </div>
      ) : (
        <main ref={main} data-scroll-root className={cx('min-h-0 min-w-0 flex-1', listDetailActive ? 'overflow-hidden' : 'overflow-y-auto overflow-x-hidden', !listDetailActive && view.name !== 'store' && '[scrollbar-gutter:stable]')}>
          {renderView()}
        </main>
      )}
      {shellNavigation === 'sourcebar' && (
        <SourceFooter
          sessions={sessionsWithTitles}
          jobs={activeJobs}
          sessionStartedAt={sessionStartedAt}
          onStop={(id) => stop(id, false)}
          onOpenDownloads={() => setView({ name: 'downloads' })}
          games={games}
          lastScan={lastScan}
          online={online}
        />
      )}

      {addOpen && <AddGameModal onClose={() => setAddOpen(false)} onAdd={addGame} />}

      {/* The command palette (issue #124) is one dialog at the app root; the
          shell reaches it through openCommandPalette(). */}
      <CommandPalette
        games={games}
        currentGame={currentGame}
        session={currentGame ? sessions[currentGame.id] : undefined}
        stores={storePlugins}
        onOpenGame={openGame}
        onNavigate={setView}
        onOpenStore={(id) => setView({ name: 'store', plugin: id })}
        onOpenSettings={openSettings}
        onPlay={launch}
        onStop={(id) => stop(id, false)}
        onInstall={(game) => runJob('install', game)}
        onOpenGameSettings={openGameSettings}
        onRedeem={redeemStores.length > 0 ? () => setRedeemOpen(true) : undefined}
        onManageCollections={() => setCollectionsDialog({})}
        onAddGame={() => setAddOpen(true)}
        onOpenFriends={() => setFriendsOpen((v) => !v)}
        collections={collections}
        collectionTotals={collectionTotals}
        collectionId={view.name === 'library' ? view.collection ?? null : null}
        onShowCollection={(id) => setView({ name: 'library', collection: id })}
        onNewCollection={() => setCollectionsDialog({ mode: 'new' })}
        sessions={sessionsWithTitles}
        sourceLogos={sourceLogos}
      />

      <CloudSavesHost games={games} onNotify={notify} onLog={log} onLaunch={launch} />
      <FamilyWarningHost games={games} />
      <TermsHost />
      <LaunchChoiceHost />
      <JobTermsHost jobs={activeJobs} />

      {redeemOpen && redeemStores.length > 0 && <RedeemDialog stores={redeemStores} onClose={() => setRedeemOpen(false)} />}
      {collectionsDialog && (
        <CollectionsDialog
          collections={collections}
          games={games}
          gameId={collectionsDialog.gameId}
          mode={collectionsDialog.mode}
          onChanged={setCollections}
          onClose={() => setCollectionsDialog(null)}
        />
      )}

      {/* The friends presentation decides (issue #156): panel beside the
          stage, or the modal here. */}
      {friendsOpen && !isFriendsPanel && (
        <FriendsModal
          views={social}
          labels={socialLabels}
          plugins={plugins}
          inLibrary={(id) => libraryIds.has(id)}
          onClose={closeFriends}
          onSetEnabled={(plugin, enabled) =>
            Effect.runPromise(LauncherApi.setSocialEnabled(plugin, enabled)).then(refreshSocial).catch((err) => notify(coreErrMsg(err), 'err'))}
          onSetStatus={(plugin, state: SocialStatus) =>
            Effect.runPromise(LauncherApi.setSocialStatus(plugin, state)).catch((err) => notify(coreErrMsg(err), 'err'))}
          onSetPlaying={(plugin, show) =>
            Effect.runPromise(LauncherApi.setSocialPlaying(plugin, show)).then(refreshSocial).catch((err) => notify(coreErrMsg(err), 'err'))}
          onReconnect={(plugin) =>
            Effect.runPromise(LauncherApi.restartSocial(plugin)).then(refreshSocial).catch((err) => notify(coreErrMsg(err), 'err'))}
          onOpenGame={(id) => { closeFriends(); openGame(id); }}
          unreadOf={chat.unreadOf}
          onOpenChat={(plugin, friend) => chat.open(plugin, friend.id)}
          chatAlerts={chat.alerts}
          onSetChatAlerts={chat.setAlerts}
          chat={chatPanel}
          onBackFromChat={chat.close}
        />
      )}

      <Toaster storeOpen={view.name === 'store'} />
    </div>
    </TooltipProvider>
  );
}

// The app root (issue #140): the router provider, so AppContent's useView()
// always has context. Each mount builds its own hash-history router, so a
// reload restores the route from the current hash and tests stay isolated.
export function App() {
  const [router] = useState(() => createAppRouter(AppContent));
  return <RouterProvider router={router} />;
}

export default App;
