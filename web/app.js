"use strict";

// ------------------------------------------------------------------
// discover weakly — PWA client
//
// Grid model: weeks are columns (oldest on the left, newest on the right);
// songs are rows within a week. The joystick sets a travel direction over that
// grid; the loop mode decides what happens at the edges. Playback is driven on
// a real Spotify Connect device: we play one track, poll playback state, and
// when a track nears its end we advance to the next grid cell and play it.
// ------------------------------------------------------------------

const $ = (sel) => document.querySelector(sel);
const api = {
  // opts.silent suppresses the top flash banner — for background calls
  // (polling, device refresh) where flashing on every failure would spam.
  async get(path, opts) { return handle(await fetch(path, { headers: { "Accept": "application/json" } }), opts); },
  async send(path, method, body, opts) {
    return handle(await fetch(path, {
      method,
      headers: { "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    }), opts);
  },
};
async function handle(res, opts) {
  const silent = opts && opts.silent;
  if (res.status === 401) { showLogin(); throw new Error("unauthorized"); }
  const text = await res.text();
  let data = {};
  try { data = text ? JSON.parse(text) : {}; }
  catch (e) { /* non-JSON body (e.g. proxy error page) — fall back to status */ }
  if (!res.ok) {
    const msg = data.error || res.statusText || "Request failed";
    if (!silent) flashError(msg);
    throw new Error(msg);
  }
  return data;
}

// ---------- Loop modes ----------
const MODES = [
  { id: "repeat-one",   icon: "🔂", title: "Repeat song",     sub: "Loop the current song." },
  { id: "repeat-week",  icon: "🔁", title: "Repeat week",     sub: "Loop this week's playlist." },
  { id: "through-time", icon: "♾️", title: "Through time",    sub: "Flow across weeks, into the past or future." },
  { id: "snake",        icon: "🐍", title: "Snake",           sub: "Wander the grid. +1 per song." },
];

const PLAY_SVG  = '<svg viewBox="0 0 24 24" width="26" height="26"><path fill="currentColor" d="M8 5v14l11-7z"/></svg>';
const PAUSE_SVG = '<svg viewBox="0 0 24 24" width="26" height="26"><path fill="currentColor" d="M6 5h4v14H6zM14 5h4v14h-4z"/></svg>';
const CHECK_SVG = '<svg viewBox="0 0 24 24" width="16" height="16"><path fill="currentColor" d="M9 16.17 4.83 12l-1.42 1.41L9 19 21 7l-1.41-1.41z"/></svg>';
const PLUS_SVG  = '<svg viewBox="0 0 24 24" width="16" height="16"><path fill="currentColor" d="M11 11V5h2v6h6v2h-6v6h-2v-6H5v-2z"/></svg>';

// ---------- App state ----------
const state = {
  weeks: [],            // [{week_start, tracks:[{uri,name,artists,album,cover_url,duration_ms}]}]
  viewedWeek: 0,        // index of the horizontally-centered week
  cursor: null,         // {w, s} currently-playing (or selected) cell
  direction: "down",    // up | down | left | right — travel vector
  timeDir: +1,          // through-time: +1 future (right), -1 past (left)
  mode: "through-time",
  playing: false,
  deviceId: null,
  advancedForUri: null, // guards against double-advancing one track
  lastItemUri: null,    // uri Spotify last reported (playing or paused)
  snake: { trail: [], score: 0, dir: "down" },
  poller: null,
  liked: {},            // uri -> bool: tracks in the user's Spotify library
};

// ==================================================================
// Boot
// ==================================================================
(async function boot() {
  registerSW();
  buildLoopList();
  wireControls();
  try {
    const me = await api.get("/api/me");
    onLoggedIn(me);
  } catch (e) {
    // showLogin already called on 401
  }
})();

function showLogin() {
  if (state.poller) { clearInterval(state.poller); state.poller = null; }
  $("#app").classList.add("hidden");
  $("#settings").classList.add("hidden");
  $("#login").classList.remove("hidden");
}

async function onLoggedIn(me) {
  $("#login").classList.add("hidden");
  $("#app").classList.remove("hidden");
  $("#account-name").textContent = me.display_name || me.spotify_id;
  applyMode(state.mode);
  await loadWeeks();
  await refreshDevices();
  startPolling();
}

// ==================================================================
// Weeks / grid rendering
// ==================================================================
async function loadWeeks() {
  const data = await api.get("/api/weeks");
  // Tracks are marshalled with omitempty; normalise so the grid code can
  // always assume an array.
  state.weeks = (data.weeks || []).map((w) => ({ ...w, tracks: w.tracks || [] }));
  renderWeeks();
}

function renderWeeks() {
  const wrap = $("#weeks");
  wrap.innerHTML = "";
  if (state.weeks.length === 0) {
    $("#empty").classList.remove("hidden");
    $("#week-label-text").textContent = "";
    return;
  }
  $("#empty").classList.add("hidden");

  state.weeks.forEach((week, wi) => {
    const col = document.createElement("div");
    col.className = "week";
    col.dataset.w = wi;
    week.tracks.forEach((t, si) => col.appendChild(songCard(t, wi, si)));
    col.addEventListener("scroll", onWeekScroll, { passive: true });
    wrap.appendChild(col);
  });

  // Start on the newest week (rightmost), like opening to "this week".
  requestAnimationFrame(() => {
    wrap.scrollLeft = wrap.scrollWidth;
    state.viewedWeek = state.weeks.length - 1;
    updateWeekLabel();
    // Re-renders (e.g. after a manual sync) rebuild the cards, so restore the
    // playing highlight on the fresh DOM.
    if (state.playing && state.cursor) highlightPlaying(state.cursor);
    // Pull liked status for the week we land on.
    fetchLikedForWeek(state.viewedWeek);
  });
}

function songCard(track, wi, si) {
  const card = document.createElement("div");
  card.className = "card";
  card.dataset.w = wi;
  card.dataset.s = si;

  if (track.cover_url) {
    const img = document.createElement("img");
    img.className = "card-cover";
    img.loading = "lazy";
    img.src = track.cover_url;
    img.alt = "";
    card.appendChild(img);
  } else {
    const ph = document.createElement("div");
    ph.className = "card-cover card-cover-fallback";
    ph.textContent = "♪";
    card.appendChild(ph);
  }

  const meta = document.createElement("div");
  meta.className = "card-meta";
  const title = document.createElement("div");
  title.className = "card-title";
  title.textContent = track.name;
  const artist = document.createElement("div");
  artist.className = "card-artist";
  artist.textContent = track.artists;
  meta.append(title, artist);
  card.appendChild(meta);

  const dur = document.createElement("div");
  dur.className = "card-dur";
  dur.textContent = fmtDuration(track.duration_ms);
  card.appendChild(dur);

  const like = document.createElement("button");
  like.type = "button";
  like.className = "like-btn";
  like.dataset.uri = track.uri;
  applyLikeBtn(like, track.uri);
  // Stop the tap from also selecting/playing the song.
  like.addEventListener("click", (e) => { e.stopPropagation(); toggleLike(track.uri); });
  card.appendChild(like);

  card.addEventListener("click", () => onSelectSong(wi, si));
  return card;
}

function onSelectSong(wi, si) {
  if (state.mode === "snake") { steerSnakeTo(wi, si); return; }
  // A click plays the song straight away, continuing down the week from here.
  state.direction = "down";
  playCursor({ w: wi, s: si });
}

// ==================================================================
// Liked songs (Spotify library)
// ==================================================================

// applyLikeBtn syncs a single like button's look + label to state.liked.
function applyLikeBtn(btn, uri) {
  const liked = !!state.liked[uri];
  btn.classList.toggle("liked", liked);
  btn.innerHTML = liked ? CHECK_SVG : PLUS_SVG;
  btn.setAttribute("aria-label", liked ? "Remove from library" : "Add to library");
  btn.title = liked ? "In your library" : "Add to library";
}

// setLiked records the liked state for a uri and refreshes every card showing
// it (a track can appear in several weeks), plus the header count.
function setLiked(uri, liked) {
  state.liked[uri] = liked;
  document.querySelectorAll(`.like-btn[data-uri="${uri}"]`).forEach((b) => applyLikeBtn(b, uri));
  updateWeekLabel();
}

// refreshLikeButtonsForWeek re-applies the liked state to the buttons in one
// week column after a fresh render or a liked-status fetch.
function refreshLikeButtonsForWeek(wi) {
  const col = document.querySelector(`.week[data-w="${wi}"]`);
  if (!col) return;
  col.querySelectorAll(".like-btn").forEach((b) => applyLikeBtn(b, b.dataset.uri));
}

// fetchLikedForWeek asks the backend which of a week's tracks are in the user's
// library and updates the cards + header count. Silent: a failure shouldn't
// flash the error banner during normal scrolling.
async function fetchLikedForWeek(wi) {
  const w = state.weeks[wi];
  if (!w || !w.tracks.length) return;
  const ids = w.tracks.map((t) => t.uri).join(",");
  try {
    const data = await api.get("/api/liked?ids=" + encodeURIComponent(ids), { silent: true });
    Object.assign(state.liked, data.liked || {});
    refreshLikeButtonsForWeek(wi);
    updateWeekLabel();
  } catch (e) { /* silent */ }
}

async function toggleLike(uri) {
  const liked = !!state.liked[uri];
  // Optimistically flip the UI, revert on failure.
  setLiked(uri, !liked);
  try {
    await api.send("/api/liked", liked ? "DELETE" : "PUT", { uri });
  } catch (e) {
    setLiked(uri, liked); // revert
  }
}

// ==================================================================
// Cursor / highlight
// ==================================================================
function setCursor(c, asSelection) {
  state.cursor = c;
  document.querySelectorAll(".card.selected").forEach((el) => el.classList.remove("selected"));
  if (asSelection) {
    const el = cardEl(c);
    if (el) el.classList.add("selected");
  }
}

function cardEl(c) {
  return document.querySelector(`.card[data-w="${c.w}"][data-s="${c.s}"]`);
}

function highlightPlaying(c) {
  document.querySelectorAll(".card.playing").forEach((el) => el.classList.remove("playing"));
  if (!c) return;
  const el = cardEl(c);
  if (el) {
    el.classList.add("playing");
    if (state.mode === "snake") el.scrollIntoView({ block: "center", inline: "center", behavior: "smooth" });
  }
}

function trackAt(c) {
  const w = state.weeks[c.w];
  if (!w) return null;
  return w.tracks[c.s] || null;
}

// ==================================================================
// Playback engine
// ==================================================================
async function playCursor(c) {
  const track = trackAt(c);
  if (!track) return;
  setCursor(c, false);
  try {
    await api.send("/api/player/play", "PUT", {
      device_id: state.deviceId || "",
      uris: [track.uri],
    });
    state.playing = true;
    setPlayIcon(true);
    highlightPlaying(c);
  } catch (e) {
    handlePlayError(e);
  }
}

function handlePlayError(e) {
  // The flash banner already shows the API's message; here we only nudge the
  // user toward picking a device when that's the underlying problem.
  const msg = String(e.message || e).toLowerCase();
  if (msg.includes("no active device") || msg.includes("no_active_device") || msg.includes("404")) {
    openDeviceList();
  }
}

// startPlaybackFrom decides where to begin when the user hits play/joystick.
function startPlaybackFrom(direction) {
  state.direction = direction;
  if (direction === "left") state.timeDir = -1;
  if (direction === "right") state.timeDir = +1;
  let c = state.cursor;
  if (!c) c = { w: state.viewedWeek, s: 0 }; // nothing selected → viewed week, top
  playCursor(c);
}

// skipTrack jumps to the previous/next song within the current week (wrapping
// around) and plays it — the side buttons flanking the joystick.
async function skipTrack(dir) {
  let c = state.cursor;
  if (!c) c = { w: state.viewedWeek, s: 0 };
  const week = state.weeks[c.w];
  if (!week || !week.tracks.length) return;
  const len = week.tracks.length;
  const s = (c.s + (dir === "next" ? 1 : -1) + len) % len;
  state.direction = dir === "next" ? "down" : "up";
  await playCursor({ w: c.w, s });
}

// advance moves the cursor one cell per the mode and plays it. Called when the
// current track nears its end.
function advance() {
  if (!state.cursor) return;
  if (state.mode === "snake") { snakeAdvance(); return; }

  let next = null;
  if (state.mode === "repeat-one") {
    next = state.cursor;
  } else if (state.mode === "repeat-week") {
    next = stepRepeatWeek(state.cursor, state.direction);
  } else { // through-time
    next = stepThroughTime(state.cursor, state.direction);
  }
  if (next) playCursor(next);
  else stopPlayback();
}

function inBounds(c) {
  return c.w >= 0 && c.w < state.weeks.length &&
         c.s >= 0 && c.s < (state.weeks[c.w] ? state.weeks[c.w].tracks.length : 0);
}
function step(c, dir) {
  if (dir === "down") return { w: c.w, s: c.s + 1 };
  if (dir === "up") return { w: c.w, s: c.s - 1 };
  if (dir === "left") return { w: c.w - 1, s: c.s };
  return { w: c.w + 1, s: c.s }; // right
}
function lastSong(wi) { return state.weeks[wi].tracks.length - 1; }

function stepRepeatWeek(c, dir) {
  const len = state.weeks[c.w].tracks.length;
  const goUp = dir === "up";
  const s = goUp ? (c.s - 1 + len) % len : (c.s + 1) % len; // wrap within the week
  return { w: c.w, s };
}

function stepThroughTime(c, dir) {
  // Vertical moves flow the column; at the column edge, cross into the adjacent
  // week (future/past), wrapping around the whole archive like an ouroboros.
  if (dir === "left" || dir === "right") {
    state.timeDir = dir === "right" ? +1 : -1;
    let nw = c.w + state.timeDir;
    if (nw >= state.weeks.length) nw = 0;
    if (nw < 0) nw = state.weeks.length - 1;
    const s = Math.min(c.s, lastSong(nw));
    return { w: nw, s };
  }
  const goUp = dir === "up";
  const next = step(c, dir);
  if (next.s >= 0 && next.s < state.weeks[c.w].tracks.length) return next;
  // crossed the top/bottom of the week → jump to the adjacent week in time
  let nw = c.w + state.timeDir;
  if (nw >= state.weeks.length) nw = 0;
  if (nw < 0) nw = state.weeks.length - 1;
  return { w: nw, s: goUp ? lastSong(nw) : 0 };
}

async function togglePlayPause() {
  if (state.playing) {
    try {
      await api.send("/api/player/pause", "PUT", { device_id: state.deviceId || "" });
    } catch (e) { /* ignore */ }
    stopPlayback();
    return;
  }
  // When the paused track is the cursor's track, resume it in place instead of
  // restarting it from the beginning.
  if (state.cursor && state.lastItemUri && trackUri(state.cursor) === state.lastItemUri) {
    try {
      await api.send("/api/player/play", "PUT", { device_id: state.deviceId || "" }, { silent: true });
      state.playing = true;
      setPlayIcon(true);
      highlightPlaying(state.cursor);
      return;
    } catch (e) { /* fall through to a fresh play */ }
  }
  // Otherwise play from the cursor; with no cursor, viewed week from the top.
  if (state.cursor) startPlaybackFrom(state.direction);
  else startPlaybackFrom("down");
}

function stopPlayback() {
  state.playing = false;
  setPlayIcon(false);
}

function setPlayIcon(playing) {
  $("#joy-icon").innerHTML = playing ? PAUSE_SVG : PLAY_SVG;
}

// ==================================================================
// Snake mode
// ==================================================================
function enterSnake() {
  $("#app").classList.add("snake");
  $("#weeks").classList.add("snake-mode");
  $("#weeks").style.transform = "scale(0.62)";
  $("#snake-hud").classList.remove("hidden");
  state.snake = { trail: [], score: 0, dir: state.direction === "up" ? "down" : state.direction };
  if (!state.cursor) state.cursor = { w: state.viewedWeek, s: 0 };
  state.snake.trail = [state.cursor];
  renderSnakeTrail();
  updateSnakeScore(0);
}
function exitSnake() {
  $("#app").classList.remove("snake");
  $("#weeks").classList.remove("snake-mode");
  $("#weeks").style.transform = "";
  $("#snake-hud").classList.add("hidden");
  document.querySelectorAll(".card.trail").forEach((el) => el.classList.remove("trail"));
}

function steerSnakeTo(wi, si) {
  // Tapping a neighbouring cell steers the snake toward it.
  const head = state.cursor;
  if (!head) return;
  if (wi === head.w && si === head.s + 1) state.snake.dir = "down";
  else if (wi === head.w && si === head.s - 1) state.snake.dir = "up";
  else if (wi === head.w - 1 && si === head.s) state.snake.dir = "left";
  else if (wi === head.w + 1 && si === head.s) state.snake.dir = "right";
  else toast("Tap an adjacent song to steer");
}

function snakeAdvance() {
  const head = state.cursor;
  const tried = [state.snake.dir, perp(state.snake.dir)[0], perp(state.snake.dir)[1], opposite(state.snake.dir)];
  let next = null;
  for (const dir of tried) {
    const cand = step(head, dir);
    if (inBounds(cand) && !inTrail(cand)) { next = cand; state.snake.dir = dir; break; }
  }
  if (!next) {
    // Boxed in — the snake eats its tail: reset the trail and keep the score.
    state.snake.trail = [head];
    for (const dir of [state.snake.dir, ...perp(state.snake.dir), opposite(state.snake.dir)]) {
      const cand = step(head, dir);
      if (inBounds(cand)) { next = cand; state.snake.dir = dir; break; }
    }
    if (!next) return;
  }
  state.snake.trail.push(next);
  updateSnakeScore(state.snake.score + 1);
  renderSnakeTrail();
  playCursor(next);
}

function inTrail(c) { return state.snake.trail.some((t) => t.w === c.w && t.s === c.s); }
function opposite(d) { return { up: "down", down: "up", left: "right", right: "left" }[d]; }
function perp(d) { return (d === "up" || d === "down") ? ["left", "right"] : ["up", "down"]; }

function renderSnakeTrail() {
  document.querySelectorAll(".card.trail").forEach((el) => el.classList.remove("trail"));
  state.snake.trail.forEach((c) => {
    const el = cardEl(c);
    if (el) el.classList.add("trail");
  });
}
function updateSnakeScore(v) { state.snake.score = v; $("#snake-score").textContent = v; }

// ==================================================================
// Player state polling
// ==================================================================
function startPolling() {
  if (state.poller) clearInterval(state.poller);
  pollOnce();
  state.poller = setInterval(pollOnce, 2500);
}

async function pollOnce() {
  let st;
  try { st = (await api.get("/api/player", { silent: true })).state; }
  catch (e) { return; }

  if (!st) {
    if (state.playing) stopPlayback();
    state.lastItemUri = null;
    return;
  }
  if (st.item && st.item.uri) state.lastItemUri = st.item.uri;

  // Adopt the device Spotify is actually using if we haven't picked one.
  if (!state.deviceId && st.device && st.device.id) {
    state.deviceId = st.device.id;
    markDeviceSelected();
  }

  const wasPlaying = state.playing;
  state.playing = st.is_playing;
  setPlayIcon(st.is_playing);

  // Near-end detection → advance one cell in the current mode/direction. The
  // guard is re-armed once the guarded track is playing with time to spare
  // again (a fresh play of the same uri, e.g. repeat-one), so a poll that
  // still sees the old track finishing can't double-advance.
  if (st.is_playing && st.item && st.item.duration_ms) {
    const remaining = st.item.duration_ms - st.progress_ms;
    if (remaining >= 2600 && state.advancedForUri === st.item.uri) {
      state.advancedForUri = null;
    }
    if (remaining < 2600 && state.advancedForUri !== st.item.uri && state.cursor) {
      state.advancedForUri = st.item.uri;
      advance();
    }
  }
  // Keep the green border in sync if Spotify's current track matches a cell —
  // but don't snap back to a track we just advanced away from.
  if (st.item && st.item.uri && state.advancedForUri !== st.item.uri &&
      (!state.cursor || trackUri(state.cursor) !== st.item.uri)) {
    const found = findCellByUri(st.item.uri);
    if (found) { state.cursor = found; highlightPlaying(found); }
  }
  if (wasPlaying && !st.is_playing) { /* paused elsewhere */ }
}

function trackUri(c) { const t = trackAt(c); return t ? t.uri : null; }
function findCellByUri(uri) {
  for (let w = 0; w < state.weeks.length; w++) {
    const idx = state.weeks[w].tracks.findIndex((t) => t.uri === uri);
    if (idx >= 0) return { w, s: idx };
  }
  return null;
}

// ==================================================================
// Devices
// ==================================================================
async function refreshDevices() {
  try {
    const data = await api.get("/api/player/devices", { silent: true });
    renderDeviceList(data.devices || []);
    const active = (data.devices || []).find((d) => d.is_active);
    if (active && !state.deviceId) { state.deviceId = active.id; }
    markDeviceSelected();
  } catch (e) { /* ignore */ }
}

function renderDeviceList(devices) {
  const list = $("#device-list");
  list.innerHTML = "";
  if (devices.length === 0) {
    const empty = document.createElement("div");
    empty.className = "device-item";
    empty.textContent = "No devices found — open Spotify somewhere.";
    list.appendChild(empty);
  }
  devices.forEach((d) => {
    const item = document.createElement("div");
    item.className = "device-item";
    item.dataset.id = d.id;
    const name = document.createElement("span");
    name.textContent = d.name;
    const type = document.createElement("span");
    type.className = "dtype";
    type.textContent = d.type;
    item.append(name, type);
    item.addEventListener("click", () => {
      state.deviceId = d.id;
      markDeviceSelected();
      closeDeviceList();
    });
    list.appendChild(item);
  });
  markDeviceSelected();
}

function markDeviceSelected() {
  const items = document.querySelectorAll(".device-item");
  let name = null;
  items.forEach((el) => {
    const sel = el.dataset.id && el.dataset.id === state.deviceId;
    el.classList.toggle("selected", !!sel);
    if (sel) name = el.querySelector("span").textContent;
  });
  $("#device-btn").title = name || "Pick a device";
  $("#device-btn").classList.toggle("active-device", !!state.deviceId);
}

function openDeviceList() { refreshDevices(); $("#device-list").classList.remove("hidden"); }
function closeDeviceList() { $("#device-list").classList.add("hidden"); }
function toggleDeviceList() {
  const l = $("#device-list");
  if (l.classList.contains("hidden")) openDeviceList(); else closeDeviceList();
}

// ==================================================================
// Loop-mode picker
// ==================================================================
function buildLoopList() {
  const list = $("#loop-list");
  list.innerHTML = "";
  MODES.forEach((m) => {
    const item = document.createElement("div");
    item.className = "loop-item";
    item.dataset.id = m.id;
    const text = document.createElement("div");
    text.className = "loop-text";
    text.innerHTML = `<div class="loop-title">${m.title}</div><div class="loop-sub">${m.sub}</div>`;
    const ic = document.createElement("div");
    ic.className = "loop-ic";
    ic.textContent = m.icon;
    item.append(text, ic); // description left, icon right
    item.addEventListener("click", () => { applyMode(m.id); closeLoopList(); });
    list.appendChild(item);
  });
}

function applyMode(id) {
  const prev = state.mode;
  state.mode = id;
  const m = MODES.find((x) => x.id === id);
  $("#loop-btn").textContent = m.icon;
  document.querySelectorAll(".loop-item").forEach((el) =>
    el.classList.toggle("selected", el.dataset.id === id));

  // Push the repeat state Spotify itself understands (best-effort).
  const repeat = id === "repeat-one" ? "track" : id === "repeat-week" ? "context" : "off";
  api.send("/api/player/repeat", "PUT", { state: repeat, device_id: state.deviceId || "" }).catch(() => {});

  if (id === "snake" && prev !== "snake") enterSnake();
  if (id !== "snake" && prev === "snake") exitSnake();
}

function closeLoopList() { $("#loop-list").classList.add("hidden"); }
function toggleLoopList() {
  const l = $("#loop-list");
  l.classList.toggle("hidden");
}

// ==================================================================
// Controls wiring (joystick, scrolling, settings)
// ==================================================================
function wireControls() {
  setPlayIcon(false);
  wireJoystick();

  $("#prev-btn").addEventListener("click", () => skipTrack("prev"));
  $("#next-btn").addEventListener("click", () => skipTrack("next"));
  $("#device-btn").addEventListener("click", toggleDeviceList);
  $("#loop-btn").addEventListener("click", toggleLoopList);

  $("#weeks").addEventListener("scroll", onPagerScroll, { passive: true });

  // Settings sheet
  $("#settings-btn").addEventListener("click", () => $("#settings").classList.remove("hidden"));
  $("#settings-close").addEventListener("click", () => $("#settings").classList.add("hidden"));
  $("#settings").addEventListener("click", (e) => { if (e.target.id === "settings") $("#settings").classList.add("hidden"); });
  $("#sync-now").addEventListener("click", onSyncNow);
  $("#logout").addEventListener("click", onLogout);

  // Tap outside the pop-up lists closes them.
  document.addEventListener("click", (e) => {
    if (!$("#device").contains(e.target)) closeDeviceList();
    if (!$("#loop").contains(e.target)) closeLoopList();
  });

  // Tap the error flash to dismiss it early.
  const flash = $("#flash");
  if (flash) flash.addEventListener("click", () => { flash.classList.add("hidden"); clearTimeout(flashTimer); });
}

function onPagerScroll() {
  const wrap = $("#weeks");
  const idx = Math.round(wrap.scrollLeft / wrap.clientWidth);
  if (idx !== state.viewedWeek) {
    state.viewedWeek = idx;
    updateWeekLabel();
    fetchLikedForWeek(idx);
  }
}

function onWeekScroll(e) {
  $("#app").classList.toggle("scrolled", e.target.scrollTop > 12);
}

function updateWeekLabel() {
  const w = state.weeks[state.viewedWeek];
  const count = $("#week-liked-count");
  if (!w) { $("#week-label-text").textContent = ""; if (count) count.textContent = ""; return; }
  $("#week-label-text").textContent = fmtWeek(w.week_start);
  // "x/30" — liked songs in this week out of its total.
  const total = w.tracks.length;
  const liked = w.tracks.filter((t) => state.liked[t.uri]).length;
  if (count) count.textContent = total ? `${liked}/${total}` : "";
}

// ---------- Joystick: tap = play/pause, drag = direction ----------
function wireJoystick() {
  const btn = $("#joystick");
  const wrap = $(".joystick-wrap");
  let startX = 0, startY = 0, dragging = false, moved = false;
  const R = 26; // px past which a drag counts as a direction

  const onDown = (e) => {
    dragging = true; moved = false;
    const p = point(e);
    startX = p.x; startY = p.y;
    wrap.classList.add("armed");
    btn.setPointerCapture && e.pointerId != null && btn.setPointerCapture(e.pointerId);
  };
  const onMove = (e) => {
    if (!dragging) return;
    const p = point(e);
    let dx = p.x - startX, dy = p.y - startY;
    const dist = Math.hypot(dx, dy);
    if (dist > 6) moved = true;
    // clamp the knob travel for feedback
    const max = 30, k = dist > max ? max / dist : 1;
    btn.style.transform = `translate(${dx * k}px, ${dy * k}px)`;
    highlightHint(dirOf(dx, dy, R));
  };
  const onUp = (e) => {
    if (!dragging) return;
    dragging = false;
    const p = point(e);
    const dx = p.x - startX, dy = p.y - startY;
    btn.style.transform = "";
    clearHints();
    const dir = dirOf(dx, dy, R);
    if (dir) {
      wrap.classList.remove("armed");
      if (state.mode === "snake") { state.snake.dir = dir; state.direction = dir; if (!state.playing) snakeAdvance(); }
      else startPlaybackFrom(dir);
    } else if (!moved) {
      togglePlayPause();
      wrap.classList.remove("armed");
    }
  };

  btn.addEventListener("pointerdown", onDown);
  btn.addEventListener("pointermove", onMove);
  btn.addEventListener("pointerup", onUp);
  btn.addEventListener("pointercancel", () => { dragging = false; btn.style.transform = ""; clearHints(); });
}

function point(e) { return { x: e.clientX, y: e.clientY }; }
function dirOf(dx, dy, R) {
  if (Math.hypot(dx, dy) < R) return null;
  if (Math.abs(dx) > Math.abs(dy)) return dx > 0 ? "right" : "left";
  return dy > 0 ? "down" : "up";
}
function highlightHint(dir) {
  clearHints();
  if (dir) { const el = document.querySelector(`.joy-hint.${dir}`); if (el) el.classList.add("active"); }
}
function clearHints() { document.querySelectorAll(".joy-hint.active").forEach((el) => el.classList.remove("active")); }

// ==================================================================
// Settings actions
// ==================================================================
async function onSyncNow() {
  const status = $("#sync-status");
  status.textContent = "Syncing…";
  try {
    await api.send("/api/sync", "POST");
    status.textContent = "Synced. Refreshing…";
    await loadWeeks();
    status.textContent = "Up to date.";
  } catch (err) {
    status.textContent = "Sync failed.";
    // The flash banner carries the detail from the API.
  }
}

async function onLogout() {
  try { await api.send("/auth/logout", "POST"); } catch (e) {}
  if (state.poller) clearInterval(state.poller);
  showLogin();
}

// ==================================================================
// Helpers
// ==================================================================
function fmtDuration(ms) {
  const s = Math.round((ms || 0) / 1000);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

function fmtWeek(iso) {
  const d = parseISO(iso);
  const thisMon = mondayOf(new Date());
  const diffWeeks = Math.round((thisMon - d) / (7 * 864e5));
  if (diffWeeks === 0) return "this week";
  if (diffWeeks === 1) return "last week";
  return d.toLocaleDateString(undefined, { month: "short", day: "numeric" });
}
function parseISO(iso) {
  const [y, m, day] = iso.split("-").map(Number);
  return new Date(y, m - 1, day);
}
function mondayOf(date) {
  const d = new Date(date.getFullYear(), date.getMonth(), date.getDate());
  const wd = (d.getDay() + 6) % 7; // Mon=0
  d.setDate(d.getDate() - wd);
  return d;
}

let toastTimer = null;
function toast(msg) {
  const t = $("#toast");
  t.textContent = msg;
  t.classList.remove("hidden");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.add("hidden"), 3200);
}

// ---------- Error flash banner (top) ----------
let flashTimer = null;
function flashError(msg) {
  const f = $("#flash");
  if (!f) return;
  f.textContent = msg;
  f.classList.remove("hidden");
  clearTimeout(flashTimer);
  // Errors need more reading time than a toast; tap to dismiss sooner.
  flashTimer = setTimeout(() => f.classList.add("hidden"), 6000);
}

function registerSW() {
  if ("serviceWorker" in navigator) {
    navigator.serviceWorker.register("/sw.js").catch(() => {});
  }
}
