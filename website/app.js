// relayx website: the handoff figure and the copy buttons.
// No dependencies. Everything on screen is a pure function of (mode, time),
// so replaying, switching mode and reduced motion all go through one painter.

(function () {
  "use strict";

  var AGENTS = ["Claude Code", "Codex", "Gemini CLI"];

  // A script is a list of phases on a clock in seconds.
  //   work / read: a segment grows on a lane from a to b (fractions of the task)
  //   limit:       the lane's agent is out of quota at p
  //   pass:        the relayx moves from one lane to the next
  //   end:         the run is over
  var SCRIPTS = {
    with: {
      phases: [
        { k: "work", lane: 0, a: 0, b: 0.38, t0: 0.6, t1: 4.2 },
        { k: "limit", lane: 0, p: 0.38, t: 4.2 },
        { k: "pass", from: 0, to: 1, pa: 0.38, pb: 0.35, t0: 4.9, t1: 5.9, tag: "brief, about 350 tokens" },
        { k: "read", lane: 1, a: 0.35, b: 0.38, t0: 5.9, t1: 6.5 },
        { k: "work", lane: 1, a: 0.38, b: 0.74, t0: 6.5, t1: 10.0 },
        { k: "limit", lane: 1, p: 0.74, t: 10.0 },
        { k: "pass", from: 1, to: 2, pa: 0.74, pb: 0.71, t0: 10.7, t1: 11.7, tag: "brief, about 380 tokens" },
        { k: "read", lane: 2, a: 0.71, b: 0.74, t0: 11.7, t1: 12.3 },
        { k: "work", lane: 2, a: 0.74, b: 1, t0: 12.3, t1: 15.0 },
        { k: "end", t: 15.0, ok: true, text: "Task finished by the third agent." }
      ],
      log: [
        [0.2, "$ relayx run \"add a /health endpoint with a test\"", ""],
        [0.6, "relayx | starting claude on a new task", "dim"],
        [4.2, "relayx | claude reached 91% of its session limit", "err"],
        [4.5, "relayx | asking claude to stop", "dim"],
        [4.9, "relayx | passing the task to codex", "dim"],
        [5.9, "relayx | starting codex with a brief of about 350 tokens", "dim"],
        [10.0, "You've hit your usage limit.", "err"],
        [10.7, "relayx | passing the task to gemini", "dim"],
        [11.7, "relayx | starting gemini with a brief of about 380 tokens", "dim"],
        [15.0, "relayx | gemini finished the task", ""]
      ]
    },
    without: {
      phases: [
        { k: "work", lane: 0, a: 0, b: 0.38, t0: 0.6, t1: 4.2 },
        { k: "limit", lane: 0, p: 0.38, t: 4.2 },
        { k: "pass", from: 0, to: 1, pa: 0.38, pb: 0, t0: 4.9, t1: 5.9, tag: "nothing carried over" },
        { k: "read", lane: 1, a: 0, b: 0.38, t0: 5.9, t1: 8.9 },
        { k: "work", lane: 1, a: 0.38, b: 0.6, t0: 8.9, t1: 11.1 },
        { k: "limit", lane: 1, p: 0.6, t: 11.1 },
        { k: "pass", from: 1, to: 2, pa: 0.6, pb: 0, t0: 11.8, t1: 12.8, tag: "nothing carried over" },
        { k: "read", lane: 2, a: 0, b: 0.6, t0: 12.8, t1: 16.6 },
        { k: "work", lane: 2, a: 0.6, b: 0.73, t0: 16.6, t1: 17.9 },
        { k: "limit", lane: 2, p: 0.73, t: 17.9 },
        { k: "end", t: 17.9, ok: false, text: "Every agent is out of quota. Task unfinished." }
      ],
      log: [
        [0.2, "$ claude \"add a /health endpoint with a test\"", ""],
        [4.2, "You've hit your usage limit.", "err"],
        [4.9, "$ codex \"continue the /health endpoint task\"", ""],
        [5.9, "codex: reading the project", "dim"],
        [11.1, "You've hit your usage limit.", "err"],
        [11.8, "$ gemini \"continue the /health endpoint task\"", ""],
        [12.8, "gemini: reading the project", "dim"],
        [17.9, "You've hit your usage limit.", "err"]
      ]
    }
  };

  // What the shared state says once the task has got this far.
  var CHECKPOINTS = [
    [0.12, "Route registered in main.go.", 0],
    [0.3, "/health route added and compiles. Next: write the test.", 1],
    [0.62, "Test passes for GET and POST. Next: document it.", 2],
    [0.97, "README updated. All steps done.", 3]
  ];

  function clamp01(x) { return x < 0 ? 0 : x > 1 ? 1 : x; }
  function lerp(a, b, u) { return a + (b - a) * u; }
  function easeInOut(u) { return u < 0.5 ? 4 * u * u * u : 1 - Math.pow(-2 * u + 2, 3) / 2; }

  // view() turns (mode, time) into everything the painter needs.
  function view(mode, t) {
    var script = SCRIPTS[mode];
    var v = {
      segs: [[], [], []],
      status: ["waiting", "waiting", "waiting"],
      state: ["idle", "idle", "idle"],
      relayx: { p: 0, l: 0 },
      tag: null,
      progress: 0,
      worker: 0,
      end: null,
      lines: 0
    };
    script.phases.forEach(function (ph) {
      var start = ph.t0 !== undefined ? ph.t0 : ph.t;
      if (t < start) return;
      if (ph.k === "work" || ph.k === "read") {
        var u = clamp01((t - ph.t0) / (ph.t1 - ph.t0));
        var at = lerp(ph.a, ph.b, u);
        v.segs[ph.lane].push({ k: ph.k, a: ph.a, b: at });
        v.relayx = { p: at, l: ph.lane };
        if (ph.k === "work") {
          v.progress = Math.max(v.progress, at);
          v.worker = ph.lane;
          v.status[ph.lane] = "working";
          v.state[ph.lane] = "work";
        } else {
          v.status[ph.lane] = mode === "with" ? "reading the brief" : "reading the project again";
          v.state[ph.lane] = "work";
        }
        v.tag = ph.k === "read" && u < 1 ? v.tag : null;
      } else if (ph.k === "limit") {
        v.segs[ph.lane].push({ k: "limit", a: ph.p });
        v.status[ph.lane] = "limit reached";
        v.state[ph.lane] = "limit";
      } else if (ph.k === "pass") {
        var e = easeInOut(clamp01((t - ph.t0) / (ph.t1 - ph.t0)));
        v.relayx = { p: lerp(ph.pa, ph.pb, e), l: lerp(ph.from, ph.to, e) };
        v.tag = ph.tag;
        v.status[ph.to] = "taking over";
        v.state[ph.to] = "work";
      } else if (ph.k === "end") {
        v.end = ph;
        v.tag = null;
        if (ph.ok) {
          v.status[v.relayx.l] = "finished the task";
          v.state[v.relayx.l] = "done";
        }
      }
    });
    script.log.forEach(function (line) { if (t >= line[0]) v.lines++; });
    return v;
  }

  function duration(mode) {
    var phases = SCRIPTS[mode].phases;
    return phases[phases.length - 1].t;
  }

  var fig = document.getElementById("fig1");
  if (fig) {
    var lanes = Array.prototype.slice.call(fig.querySelectorAll(".lane"));
    var relayxEl = document.getElementById("relayx");
    var tagEl = document.getElementById("tag");
    var outcomeEl = document.getElementById("outcome");
    var planEls = Array.prototype.slice.call(document.querySelectorAll("#plan li"));
    var checkpointEl = document.getElementById("checkpoint");
    var byEl = document.getElementById("by");
    var logEl = document.getElementById("log");
    var replayBtn = document.getElementById("replay");
    var modeBtns = Array.prototype.slice.call(fig.querySelectorAll(".seg-btn"));
    var reduced = window.matchMedia("(prefers-reduced-motion: reduce)");

    var mode = "with";
    var frame = 0;
    var startedAt = 0;
    var shownLines = -1;

    function paint(t) {
      var v = view(mode, t);

      lanes.forEach(function (lane, i) {
        lane.dataset.state = v.state[i];
        lane.querySelector(".lane-status").textContent = v.status[i];
        var html = "";
        v.segs[i].forEach(function (s) {
          if (s.k === "limit") {
            html += '<span class="limit-mark" style="left:' + (s.a * 100) + '%"></span>';
          } else {
            html += '<span class="seg-' + s.k + '" style="left:' + (s.a * 100) + "%;width:" + ((s.b - s.a) * 100) + '%"></span>';
          }
        });
        lane.querySelector(".segs").innerHTML = html;
      });

      relayxEl.style.setProperty("--p", v.relayx.p);
      relayxEl.style.setProperty("--l", v.relayx.l);
      tagEl.style.setProperty("--p", v.relayx.p);
      tagEl.style.setProperty("--l", v.relayx.l);
      if (v.tag) tagEl.textContent = v.tag;
      tagEl.classList.toggle("on", !!v.tag);
      tagEl.classList.toggle("flip", v.relayx.p > 0.6);
      tagEl.classList.toggle("near", v.relayx.p < 0.3);

      // Shared state panel (only meaningful with relayx).
      var done = 0, text = "Nothing recorded yet.";
      CHECKPOINTS.forEach(function (c) {
        if (v.progress >= c[0]) { text = c[1]; done = c[2]; }
      });
      planEls.forEach(function (li, i) {
        li.className = i < done ? "done" : (i === done && v.progress > 0 ? "doing" : "");
      });
      checkpointEl.textContent = text;
      byEl.textContent = v.progress >= CHECKPOINTS[0][0] ? "(by " + AGENTS[v.worker] + ")" : "";

      // Terminal: rebuild only when the number of visible lines changes.
      if (v.lines !== shownLines) {
        var grow = v.lines > 0 && v.lines === shownLines + 1;
        var lines = SCRIPTS[mode].log.slice(0, v.lines);
        if (grow) {
          logEl.appendChild(logLine(lines[lines.length - 1]));
        } else {
          logEl.textContent = "";
          lines.forEach(function (l) {
            var el = logLine(l);
            el.style.animation = "none";
            logEl.appendChild(el);
          });
        }
        shownLines = v.lines;
      }

      outcomeEl.textContent = v.end ? v.end.text : "";
      fig.dataset.end = v.end ? (v.end.ok ? "ok" : "bad") : "";
    }

    function logLine(l) {
      var el = document.createElement("div");
      if (l[2]) el.className = l[2];
      el.textContent = l[1];
      return el;
    }

    function stop() {
      if (frame) cancelAnimationFrame(frame);
      frame = 0;
    }

    function play() {
      stop();
      shownLines = -1;
      logEl.textContent = "";
      if (reduced.matches) {
        // No motion: show how the run ends.
        paint(duration(mode));
        return;
      }
      startedAt = performance.now();
      var total = duration(mode);
      (function tick(now) {
        var t = (now - startedAt) / 1000;
        paint(Math.min(t, total));
        frame = t < total ? requestAnimationFrame(tick) : 0;
      })(startedAt);
    }

    modeBtns.forEach(function (btn) {
      btn.addEventListener("click", function () {
        mode = btn.dataset.mode;
        fig.dataset.mode = mode;
        modeBtns.forEach(function (b) { b.setAttribute("aria-pressed", String(b === btn)); });
        play();
      });
    });
    replayBtn.addEventListener("click", play);

    // Start once, when the figure is actually on screen.
    var seen = null;
    paint(0);
    if ("IntersectionObserver" in window) {
      seen = new IntersectionObserver(function (entries) {
        if (entries[0].isIntersecting) {
          seen.disconnect();
          play();
        }
      }, { threshold: 0.35 });
      seen.observe(fig);
    } else {
      play();
    }

    // For checking a moment of the run by hand: relayxFigure.at("with", 5.4)
    window.relayxFigure = {
      at: function (m, t) {
        if (seen) seen.disconnect();
        stop();
        mode = m;
        fig.dataset.mode = m;
        modeBtns.forEach(function (b) { b.setAttribute("aria-pressed", String(b.dataset.mode === m)); });
        shownLines = -1;
        paint(t);
      },
      duration: duration
    };
  }

  // Copy buttons: the button says what happened.
  Array.prototype.forEach.call(document.querySelectorAll(".cmd .copy"), function (btn) {
    btn.addEventListener("click", function () {
      var text = btn.parentNode.querySelector("code").textContent;
      var done = function () {
        btn.textContent = "Copied";
        btn.classList.add("copied");
        setTimeout(function () {
          btn.textContent = "Copy";
          btn.classList.remove("copied");
        }, 1600);
      };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(done, function () { fallbackCopy(text, done); });
      } else {
        fallbackCopy(text, done);
      }
    });
  });

  function fallbackCopy(text, done) {
    var area = document.createElement("textarea");
    area.value = text;
    area.setAttribute("readonly", "");
    area.style.position = "fixed";
    area.style.opacity = "0";
    document.body.appendChild(area);
    area.select();
    try { if (document.execCommand("copy")) done(); } catch (e) { /* leave the button as it is */ }
    document.body.removeChild(area);
  }
})();
