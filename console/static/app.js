// The console's script. It reads three addresses of the program it was
// served by (api/overview, api/session and api/suggestion) and draws what
// they return.
//
// Everything shown comes from the record, and much of the record comes
// from a model's output: tool names, argument names and values, finding
// details. So nothing here builds HTML from text. Every piece of text is
// put on the page with textContent, through el() below.
'use strict';

(function () {
  var REFRESH_MS = 5000;
  // How many entries of a session are drawn before "show all" is asked for.
  var SHOWN = 300;

  var LABELS = {
    outside: 'takes in outside content',
    private: 'reads private data',
    changes: 'changes something',
    sends: 'can send data out'
  };
  var TITLES = {
    sessions: 'What your agents did',
    tools: 'Tools your agents called',
    tokens: 'Tokens used',
    suggestions: 'Settings this record suggests'
  };
  // The findings the suggested settings report, for the line that turns
  // blocking on.
  var BLOCK_LINE = 'FAIL_CLOSED_TYPES=unauthorized_tool,call_limit_exceeded,token_budget_exceeded';

  var $title = document.getElementById('title');
  var $back = document.getElementById('back');
  var $note = document.getElementById('note');
  var $totals = document.getElementById('totals');
  var $view = document.getElementById('view');
  var $status = document.getElementById('status');
  var $about = document.getElementById('about');

  var state = {
    overview: null,
    detail: null,      // the session being looked at, when the route is one
    missing: false,    // that session is no longer held in memory
    suggestion: null,  // what api/suggestion returned, on that view
    copied: false,
    noticedOnly: false,
    showAll: false,
    drawn: '',         // what the page was last drawn from
    updated: null
  };

  // ---- small helpers ----

  // el('td', {class: 'num', text: '12'}, child, child…)
  function el(tag, props) {
    var node = document.createElement(tag);
    for (var key in props || {}) {
      var value = props[key];
      if (value === undefined || value === null || value === false) continue;
      if (key === 'text') node.textContent = value;
      else if (key === 'class') node.className = value;
      else if (key === 'on') for (var ev in value) node.addEventListener(ev, value[ev]);
      else node.setAttribute(key, value === true ? '' : value);
    }
    for (var i = 2; i < arguments.length; i++) {
      var kid = arguments[i];
      if (kid === undefined || kid === null || kid === false) continue;
      node.appendChild(typeof kid === 'string' ? document.createTextNode(kid) : kid);
    }
    return node;
  }

  function clear(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  var number = new Intl.NumberFormat();
  function n(value) { return number.format(value || 0); }

  function plural(count, one, many) {
    return n(count) + ' ' + (count === 1 ? one : many);
  }

  function bytes(size) {
    if (size < 1000) return size + ' B';
    if (size < 1e6) return (size / 1000).toFixed(size < 1e4 ? 1 : 0) + ' kB';
    return (size / 1e6).toFixed(1) + ' MB';
  }

  function clock(iso) {
    return new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
  }

  function dayAndClock(iso) {
    var d = new Date(iso);
    return d.toLocaleDateString([], { day: 'numeric', month: 'short' }) + ', ' + clock(iso);
  }

  function ago(iso) {
    var seconds = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000);
    if (seconds < 10) return 'just now';
    if (seconds < 90) return Math.round(seconds) + ' s ago';
    if (seconds < 5400) return Math.round(seconds / 60) + ' min ago';
    if (seconds < 129600) return Math.round(seconds / 3600) + ' h ago';
    return dayAndClock(iso);
  }

  function day(name) {
    var d = new Date(name + 'T12:00:00');
    if (isNaN(d)) return name;
    return d.toLocaleDateString([], { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' });
  }

  function sessionLink(id) {
    return el('a', { class: 'id', href: '#/session/' + encodeURIComponent(id), title: id, text: id });
  }

  // ---- where we are ----

  function route() {
    var hash = location.hash.replace(/^#\/?/, '');
    if (hash.indexOf('session/') === 0) {
      var id;
      try { id = decodeURIComponent(hash.slice('session/'.length)); } catch (e) { id = ''; }
      return { view: 'session', id: id };
    }
    return { view: TITLES[hash] ? hash : 'sessions' };
  }

  // ---- reading ----

  function read(path) {
    return fetch(path, { cache: 'no-store' }).then(function (res) {
      if (res.status === 404) return null;
      if (!res.ok) throw new Error('status ' + res.status);
      return res.json();
    });
  }

  var reading = false;
  function refresh() {
    if (reading || document.hidden) return;
    reading = true;
    var at = route();
    var wanted = [read('api/overview')];
    if (at.view === 'session') wanted.push(read('api/session?id=' + encodeURIComponent(at.id)));
    if (at.view === 'suggestions') wanted.push(read('api/suggestion'));
    Promise.all(wanted).then(function (got) {
      state.overview = got[0];
      if (at.view === 'suggestions') state.suggestion = got[1];
      state.detail = at.view === 'session' ? got[1] : null;
      state.missing = at.view === 'session' && got[1] === null;
      state.updated = new Date();
      $status.className = 'status';
      draw();
    }).catch(function () {
      $status.className = 'status down';
      $status.textContent = 'Stoplog is not answering' +
        (state.updated ? '. Last read at ' + clock(state.updated) : '');
    }).then(function () { reading = false; });
  }

  // ---- drawing ----

  function draw() {
    var at = route();
    var o = state.overview;
    if (!o) return;
    $status.textContent = 'Read at ' + clock(state.updated) + ', again every 5 seconds';

    // Draw again only when something changed, so that a page being read
    // does not jump every five seconds. Times like "3 min ago" are the
    // exception: they are part of the key through the minute.
    var key = JSON.stringify([at, o, state.detail, state.missing, state.noticedOnly, state.showAll,
      at.view === 'suggestions' ? [state.suggestion, state.copied] : null,
      Math.floor(Date.now() / 60000)]);
    if (key === state.drawn) return;
    state.drawn = key;

    var links = document.querySelectorAll('nav a');
    for (var i = 0; i < links.length; i++) {
      var current = links[i].getAttribute('data-view') === (at.view === 'session' ? 'sessions' : at.view);
      if (current) links[i].setAttribute('aria-current', 'page');
      else links[i].removeAttribute('aria-current');
    }

    drawAbout(o);
    clear($view);
    $back.hidden = at.view !== 'session';
    if (at.view === 'session') {
      $totals.hidden = true;
      $note.hidden = true;
      drawSession(at.id);
      return;
    }
    $title.textContent = TITLES[at.view];
    document.title = 'Stoplog console';
    drawNote(o);
    if (o.record.entries === 0) {
      $totals.hidden = true;
      drawEmpty(o);
      return;
    }
    if (at.view === 'suggestions') {
      $totals.hidden = true;
      drawSuggestions(state.suggestion);
      return;
    }
    drawTotals(o);
    if (at.view === 'tools') drawTools(o);
    else if (at.view === 'tokens') drawTokens(o);
    else drawSessions(o);
  }

  function drawAbout(o) {
    var parts = ['Stoplog ' + o.version + ', forwarding to ' + o.upstream + '.'];
    parts.push(o.record.argument_values
      ? 'Argument values are recorded: the start of each, masked.'
      : 'Argument values are not recorded, only their names and sizes. RECORD_ARGUMENTS=true turns them on.');
    parts.push('This page has no login. Anyone who can reach its address can read it.');
    $about.textContent = parts.join(' ');
  }

  function drawNote(o) {
    clear($note);
    var r = o.record;
    if (r.dir) {
      $note.appendChild(document.createTextNode('The record is kept in '));
      $note.appendChild(el('span', { class: 'id', text: r.dir }));
      $note.appendChild(document.createTextNode(r.retention_days > 0
        ? ', and its files are deleted after ' + plural(r.retention_days, 'day', 'days') + '. '
        : ', until you delete its files. '));
    } else {
      $note.appendChild(el('strong', { text: 'The record is kept in memory only' }));
      $note.appendChild(document.createTextNode(' and is lost when Stoplog stops. Set RECORD_DIR to keep it in files. '));
    }
    if (r.entries > 0 && r.oldest) {
      $note.appendChild(document.createTextNode(
        'This page counts the newest ' + plural(r.entries, 'entry', 'entries') + ', since ' + dayAndClock(r.oldest) + '. '));
    }
    if (r.dropped > 0) {
      $note.appendChild(el('strong', {
        text: plural(r.dropped, 'entry was', 'entries were') + ' lost because they arrived faster than they could be stored.'
      }));
    }
    $note.hidden = false;
  }

  function drawTotals(o) {
    clear($totals);
    var t = o.totals;
    function total(name, value, cls) {
      $totals.appendChild(el('div', { class: value > 0 ? cls : '' },
        el('dt', { text: name }), el('dd', { text: n(value) })));
    }
    total('Sessions', t.sessions);
    total('Tool calls', t.tool_calls);
    total('Flagged', t.flagged, 'is-flag');
    total('Blocked', t.blocked, 'is-stop');
    total('Tokens', t.tokens);
    $totals.hidden = false;
  }

  function drawEmpty(o) {
    var host = o.listen || '127.0.0.1:8888';
    if (host.charAt(0) === ':') host = 'localhost' + host;
    host = host.replace(/^(0\.0\.0\.0|\[::\])/, 'localhost');
    $view.appendChild(el('div', { class: 'panel' },
      el('div', { class: 'empty' },
        el('h2', { text: 'Nothing recorded yet' }),
        el('p', { text: 'Send your agent\u2019s model traffic through Stoplog, and every tool call the model asks for appears here within five seconds.' }),
        el('pre', { text: 'OPENAI_BASE_URL=http://' + host + '/v1\nANTHROPIC_BASE_URL=http://' + host }),
        el('p', { class: 'dim', text: 'Set the one your agent uses, then run the agent as usual. Stoplog forwards everything to ' + o.upstream + '.' }))));
  }

  function count(value, cls) {
    return el('td', { class: 'num' + (value > 0 && cls ? ' ' + cls : (value > 0 ? '' : ' dim')), text: n(value) });
  }

  function table(heads, rows) {
    var head = el('tr');
    heads.forEach(function (h) {
      head.appendChild(el('th', { class: h.cls, scope: 'col', text: h.text }));
    });
    var body = el('tbody');
    rows.forEach(function (row) { body.appendChild(row); });
    return el('div', { class: 'panel' }, el('table', null, el('thead', null, head), body));
  }

  function drawSessions(o) {
    // The user column is there only when some agent names its users.
    var users = o.sessions.some(function (s) { return s.user; });
    var rows = o.sessions.map(function (s) {
      var open = function () { location.hash = '#/session/' + encodeURIComponent(s.id); };
      return el('tr', { class: 'link', on: { click: open } },
        el('td', null, sessionLink(s.id)),
        el('td', { class: 'hide-narrow' + (s.role ? '' : ' dim'), text: s.role || 'none given' }),
        users ? el('td', { class: 'hide-narrow' + (s.user ? '' : ' dim') },
          s.user ? el('span', { class: 'id', title: s.user, text: s.user }) : 'none given') : null,
        el('td', { class: 'when hide-narrow', title: new Date(s.last).toLocaleString(), text: ago(s.last) }),
        count(s.tool_calls),
        count(s.flagged, 'flagged'),
        count(s.blocked, 'stopped'),
        el('td', { class: 'num hide-narrow' + (s.tokens ? '' : ' dim'), text: n(s.tokens) }));
    });
    $view.appendChild(table([
      { text: 'Session' }, { text: 'Agent role', cls: 'hide-narrow' },
      users ? { text: 'User', cls: 'hide-narrow' } : null,
      { text: 'Last active', cls: 'hide-narrow' },
      { text: 'Tool calls', cls: 'num' }, { text: 'Flagged', cls: 'num' }, { text: 'Blocked', cls: 'num' },
      { text: 'Tokens', cls: 'num hide-narrow' }
    ].filter(Boolean), rows));
    if (o.more_sessions > 0) {
      $view.appendChild(el('p', { class: 'note', text: plural(o.more_sessions, 'older session is', 'older sessions are') + ' not listed.' }));
    }
  }

  function share(value, most) {
    if (!(value > 0 && most > 0)) return el('td', { class: 'share hide-narrow' });
    var bar = el('span');
    bar.style.width = Math.max(1, Math.round(100 * value / most)) + '%';
    return el('td', { class: 'share hide-narrow' }, bar);
  }

  function drawTools(o) {
    if (o.tools.length === 0) {
      $view.appendChild(el('p', { class: 'note', text: 'No tool call is in the record yet.' }));
      return;
    }
    var most = o.tools[0].calls;
    var anyLabel = false;
    var rows = o.tools.map(function (t) {
      var labels = el('div', { class: 'labels' });
      (t.labels || []).forEach(function (name) {
        anyLabel = true;
        labels.appendChild(el('span', { class: 'label', text: LABELS[name] || name }));
      });
      return el('tr', null,
        el('td', null, el('span', { class: 'id', title: t.name, text: t.name })),
        el('td', { class: (t.labels || []).length ? '' : 'dim' }, (t.labels || []).length ? labels : 'not said'),
        count(t.calls),
        share(t.calls, most),
        count(t.flagged, 'flagged'),
        count(t.blocked, 'stopped'),
        el('td', { class: 'num hide-narrow', text: n(t.sessions) }),
        el('td', { class: 'when', title: new Date(t.last).toLocaleString(), text: ago(t.last) }));
    });
    $view.appendChild(table([
      { text: 'Tool' }, { text: 'What it does' }, { text: 'Calls', cls: 'num' },
      { text: '', cls: 'hide-narrow' },
      { text: 'Flagged', cls: 'num' }, { text: 'Blocked', cls: 'num' },
      { text: 'Sessions', cls: 'num hide-narrow' }, { text: 'Last used' }
    ], rows));
    if (!anyLabel) {
      $view.appendChild(el('p', { class: 'note', text: 'Stoplog knows a tool only by its name. TOOL_LABELS says what each one does, and checks and call limits can then use it.' }));
    }
  }

  function costRows(list, name, most) {
    return list.map(function (c) {
      return el('tr', null,
        el('td', { class: c.name ? '' : 'dim', text: name(c.name) }),
        count(c.model_calls),
        el('td', { class: 'num hide-narrow', text: n(c.input) }),
        el('td', { class: 'num hide-narrow', text: n(c.output) }),
        count(c.total),
        share(c.total, most));
    });
  }

  function drawTokens(o) {
    if (o.days.length === 0) {
      $view.appendChild(el('p', { class: 'note', text: 'No answer of the model is in the record yet.' }));
      return;
    }
    var heads = function (first) {
      return [{ text: first }, { text: 'Model calls', cls: 'num' }, { text: 'Input', cls: 'num hide-narrow' },
        { text: 'Output', cls: 'num hide-narrow' }, { text: 'Tokens', cls: 'num' }, { text: '', cls: 'hide-narrow' }];
    };
    var most = function (list) {
      return list.reduce(function (m, c) { return Math.max(m, c.total); }, 0);
    };
    $view.appendChild(el('h2', { text: 'By day' }));
    $view.appendChild(table(heads('Day'), costRows(o.days, day, most(o.days))));
    $view.appendChild(el('h2', { text: 'By agent role' }));
    $view.appendChild(table(heads('Agent role'),
      costRows(o.roles, function (name) { return name || 'none given'; }, most(o.roles))));
    if (o.users.length) {
      $view.appendChild(el('h2', { text: 'By user' }));
      var userHeads = heads('User');
      var userRows = costRows(o.users, function (name) { return name || 'none given'; }, most(o.users));
      if (o.user_budget > 0) {
        // What each user has used of today's budget, after the name.
        userHeads.splice(1, 0, { text: 'Today, of ' + n(o.user_budget), cls: 'num' });
        o.users.forEach(function (u, i) {
          var over = u.name && u.today >= o.user_budget;
          userRows[i].insertBefore(el('td', {
            class: 'num' + (over ? ' stopped' : (u.today ? '' : ' dim')),
            text: u.name ? n(u.today) : '\u2013',
            title: over ? 'This user has used up today\u2019s budget.' : null
          }), userRows[i].children[1]);
        });
      }
      $view.appendChild(table(userHeads, userRows));
      $view.appendChild(el('p', { class: 'note after', text: 'A user is whoever the agent says it is working for, in the X-Stoplog-User header. Stoplog can\u2019t check that.' }));
    }
    $view.appendChild(el('p', { class: 'note', text: 'Token counts are the ones the provider reports. A streamed answer has them only when the request asks the provider to include usage.' }));
  }

  // ---- the settings the record suggests ----

  function limitName(target) {
    return target === '*' ? 'Tool calls in one session' : 'Calls to ' + target + ' in one session';
  }

  function settingsPanel(lines, withCopy) {
    var text = lines.join('\n');
    var panel = el('div', { class: 'panel settings' }, el('pre', { class: 'code', text: text }));
    // Copying needs a page the browser trusts with the clipboard: this
    // machine's own address, or https.
    if (withCopy && navigator.clipboard && window.isSecureContext) {
      panel.appendChild(el('button', {
        type: 'button', class: 'copy', text: state.copied ? 'Copied' : 'Copy',
        on: { click: function () {
          navigator.clipboard.writeText(text + '\n').then(function () {
            state.copied = true;
            draw();
            setTimeout(function () { state.copied = false; draw(); }, 2000);
          }).catch(function () {});
        } }
      }));
    }
    return panel;
  }

  function toolList(names) {
    var line = el('span');
    names.forEach(function (name, i) {
      if (i > 0) line.appendChild(document.createTextNode(', '));
      line.appendChild(el('span', { class: 'id', text: name }));
    });
    return line;
  }

  function whyLeftOut(t) {
    if (t.why === 'name') return 'Its name can\u2019t be written in a setting.';
    if (t.why === 'noticed') {
      return 'Its own calls were flagged or blocked' +
        ((t.findings || []).length ? ': ' + t.findings.join(', ').replace(/_/g, ' ') + '.' : '.');
    }
    return 'Called only in sessions where something was flagged or blocked.';
  }

  function whyFlagged(f) {
    var parts = [];
    f.unlisted.forEach(function (u) {
      parts.push(plural(u.calls, 'call', 'calls') + ' to ' + u.name + ', which is not on the list');
    });
    f.over_limit.forEach(function (u) {
      parts.push(plural(u.calls, 'call', 'calls') + ' past the limit for ' + (u.name === '*' ? 'all tools' : u.name));
    });
    if (f.over_budget) parts.push(n(f.tokens) + ' tokens, over the budget');
    return parts.join('; ');
  }

  function drawSuggestions(s) {
    if (!s) {
      $view.appendChild(el('p', { class: 'note', text: 'Reading\u2026' }));
      return;
    }
    var leftSessions = s.sessions - s.ordinary;
    if (s.lines.length === 0) {
      $view.appendChild(el('p', { class: 'note', text: s.ordinary === 0
        ? 'There is nothing to go by yet. Something was flagged or blocked in ' +
          (s.sessions === 1 ? 'the one session' : 'each of the ' + n(s.sessions) + ' sessions') +
          ' in the record, and a suggestion is made only from sessions in which nothing was.'
        : 'There is nothing to go by yet: no tool call and no token count is in the record.' }));
      return;
    }

    var basis = el('p', { class: 'note' },
      'Worked out from ' + (s.ordinary === s.sessions ? 'all ' : '') + plural(s.ordinary, 'session', 'sessions') +
      (s.ordinary === s.sessions ? '' : ' of ' + n(s.sessions)) +
      ', between ' + dayAndClock(s.first) + ' and ' + dayAndClock(s.last) + ': the ones in which nothing was flagged or blocked. ' +
      (leftSessions > 0 ? plural(leftSessions, 'session was', 'sessions were') + ' left out. ' : ''));
    if (s.thin) {
      basis.appendChild(el('strong', { text: 'That is little to go by. A week of ordinary work gives a better picture.' }));
    }
    $view.appendChild(basis);

    $view.appendChild(settingsPanel(s.lines, true));
    $view.appendChild(el('p', { class: 'note after', text:
      'These settings only report. Stoplog blocks nothing until FAIL_CLOSED_TYPES says what to block. ' +
      'Read them before you use them: they allow what your agents did while nothing was flagged, whether or not that was right.' }));

    // Where each value comes from.
    var rows = [];
    if (s.tools.length) {
      rows.push(el('tr', null,
        el('td', { text: 'Tools an agent may call' }),
        el('td', { class: 'num', text: n(s.tools.length) }),
        el('td', null, 'Called in those sessions: ', toolList(s.tools))));
    }
    s.limits.forEach(function (l) {
      rows.push(el('tr', null,
        el('td', { text: limitName(l.target) }),
        el('td', { class: 'num', text: n(l.max) }),
        el('td', { text: 'The most seen in one session: ' + n(l.seen) })));
    });
    if (s.budget) {
      rows.push(el('tr', null,
        el('td', { text: 'Tokens in one session' }),
        el('td', { class: 'num', text: n(s.budget.tokens) }),
        el('td', { text: 'The largest session: ' + n(s.budget.largest) })));
    }
    $view.appendChild(el('h2', { text: 'Where each value comes from' }));
    $view.appendChild(table([{ text: 'Setting' }, { text: 'Suggested', cls: 'num' }, { text: 'In the record' }], rows));
    $view.appendChild(el('p', { class: 'note after', text:
      'A call limit is twice the most seen in one session, and at least 5 for one tool and 20 for all tools together. ' +
      'The token budget is three times the largest session. ' +
      (s.labelled
        ? 'A tool gets a limit of its own when TOOL_LABELS says that it changes something or sends data out.'
        : 'No tool has a limit of its own, because Stoplog knows your tools only by name: say with TOOL_LABELS which ones change something or send data out.') +
      (s.budget ? '' : ' There is no token budget, because the record holds no token counts.') }));

    if (s.left_out.length) {
      $view.appendChild(el('h2', { text: 'Tools left off the list' }));
      $view.appendChild(table([{ text: 'Tool' }, { text: 'Calls', cls: 'num' }, { text: 'Why' }],
        s.left_out.map(function (t) {
          return el('tr', null,
            el('td', null, el('span', { class: 'id', title: t.name, text: t.name })),
            count(t.calls),
            el('td', { text: whyLeftOut(t) }));
        })));
      $view.appendChild(el('p', { class: 'note after', text:
        'With the list in place, a call to one of these is reported as an unauthorized tool. Add the ones your agents need.' }));
    }

    $view.appendChild(el('h2', { text: 'What these settings would have reported in this record' }));
    if (s.would_flag.length === 0) {
      $view.appendChild(el('p', { class: 'note', text: 'Nothing. No session in the record goes past them.' }));
    } else {
      $view.appendChild(table([{ text: 'Session' }, { text: 'Agent role', cls: 'hide-narrow' }, { text: 'Calls', cls: 'num' }, { text: 'What' }],
        s.would_flag.map(function (f) {
          return el('tr', null,
            el('td', null, sessionLink(f.id)),
            el('td', { class: 'hide-narrow' + (f.role ? '' : ' dim'), text: f.role || 'none given' }),
            count(f.calls),
            el('td', { text: whyFlagged(f) }));
        })));
      if (s.would_flag_more > 0) {
        $view.appendChild(el('p', { class: 'note after', text: plural(s.would_flag_more, 'more session is', 'more sessions are') + ' not listed.' }));
      }
    }
    $view.appendChild(el('p', { class: 'note after', text:
      'This is counted from the record, not run again through the checks. Once the settings report only what you want stopped, this line turns blocking on:' }));
    $view.appendChild(settingsPanel([BLOCK_LINE], false));
  }

  // ---- one session ----

  function findingLines(findings) {
    return (findings || []).map(function (f) {
      return el('p', { class: 'why' },
        el('b', { text: f.type.replace(/_/g, ' ') }),
        f.severity ? ' (' + f.severity + ')' : '',
        f.detail ? ': ' + f.detail : '');
    });
  }

  function argsLine(args) {
    if (!args || !args.length) return null;
    var line = el('p', { class: 'args' });
    args.forEach(function (a, i) {
      if (i > 0) line.appendChild(document.createTextNode(' \u00b7 '));
      line.appendChild(a.name ? el('code', { text: a.name }) : document.createTextNode('arguments'));
      line.appendChild(document.createTextNode(' ' + bytes(a.size)));
      if (a.value) {
        line.appendChild(document.createTextNode(' '));
        line.appendChild(el('span', { class: 'value', text: a.value }));
      }
    });
    return line;
  }

  function entryRow(e) {
    var cls = e.decision === 'blocked' ? 'is-stop' : (e.decision === 'flagged' ? 'is-flag' : '');
    var badge = e.decision === 'blocked' ? el('span', { class: 'badge stop', text: 'Blocked' })
      : e.decision === 'flagged' ? el('span', { class: 'badge flag', text: 'Flagged' })
      : e.kind === 'tool_call' ? el('span', { class: 'badge', text: 'Allowed' })
      : el('span');
    var what = el('div', { class: 'what' });

    if (e.kind === 'tool_call') {
      what.appendChild(el('p', null,
        el('span', { class: 'id', text: e.tool }),
        e.source === 'history' ? el('span', { class: 'dim', text: '  seen in the conversation, after it ran' }) : null));
      var args = argsLine(e.args);
      if (args) what.appendChild(args);
    } else if (e.kind === 'model_call') {
      cls += ' quiet';
      var t = e.tokens;
      what.appendChild(el('p', {
        text: 'Model answered' + (e.model ? ' \u00b7 ' + e.model : '') +
          (t ? ' \u00b7 ' + n(t.input) + ' tokens in, ' + n(t.output) + ' out' : ' \u00b7 no token counts')
      }));
    } else if (e.kind === 'request_blocked') {
      what.appendChild(el('p', { text: 'Stoplog refused to forward the agent\u2019s request to the model' }));
    } else {
      what.appendChild(el('p', null, 'Noticed afterwards',
        e.tool ? ', about ' : '', e.tool ? el('span', { class: 'id', text: e.tool }) : null));
    }
    findingLines(e.findings).forEach(function (line) { what.appendChild(line); });

    return el('li', { class: cls.trim() },
      el('time', { datetime: e.time, title: new Date(e.time).toLocaleString(), text: clock(e.time) }),
      badge, what);
  }

  function drawSession(id) {
    document.title = id + ' \u00b7 Stoplog console';
    $title.textContent = 'Session ' + id;
    if (state.missing || !state.detail) {
      $view.appendChild(el('p', { class: 'note', text: state.missing
        ? 'No entry of this session is held in memory any more. Older entries are in the record\u2019s files, when RECORD_DIR is set.'
        : 'Reading\u2026' }));
      return;
    }
    var d = state.detail;
    var s = d.session;

    var facts = el('p', { class: 'facts' });
    function fact(name, value) { facts.appendChild(el('span', null, name + ' ', value)); }
    fact('Agent role', el('b', { text: s.role || 'none given' }));
    if (s.user) fact('User', el('b', { text: s.user }));
    if (s.parent) fact('Started by', sessionLink(s.parent));
    fact('From', el('b', { text: dayAndClock(s.first) }));
    fact('to', el('b', { text: clock(s.last) }));
    fact('Tool calls', el('b', { text: n(s.tool_calls) }));
    fact('Flagged', el('b', { class: s.flagged ? 'flagged' : '', text: n(s.flagged) }));
    fact('Blocked', el('b', { class: s.blocked ? 'stopped' : '', text: n(s.blocked) }));
    fact('Tokens', el('b', { text: n(s.tokens) }));
    $view.appendChild(facts);

    if (d.children.length) {
      var kids = el('p', { class: 'facts' }, 'Sessions it started ');
      d.children.forEach(function (child) { kids.appendChild(sessionLink(child)); });
      $view.appendChild(kids);
    }

    function choice(text, noticed) {
      return el('button', {
        type: 'button', 'aria-pressed': String(state.noticedOnly === noticed), text: text,
        on: { click: function () { state.noticedOnly = noticed; state.showAll = false; draw(); } }
      });
    }
    $view.appendChild(el('div', { class: 'filter', role: 'group', 'aria-label': 'Which entries to show' },
      choice('Everything', false), choice('Flagged and blocked', true)));

    var entries = d.entries;
    if (state.noticedOnly) {
      entries = entries.filter(function (e) { return e.decision === 'flagged' || e.decision === 'blocked'; });
    }
    var hidden = state.showAll ? 0 : Math.max(0, entries.length - SHOWN);
    var list = el('ol', { class: 'timeline' });
    entries.slice(hidden).forEach(function (e) { list.appendChild(entryRow(e)); });

    var panel = el('div', { class: 'panel' });
    if (entries.length === 0) {
      panel.appendChild(el('p', { class: 'more', text: 'Nothing in this session was flagged or blocked.' }));
    }
    if (hidden > 0) {
      panel.appendChild(el('p', { class: 'more' },
        'The newest ' + n(SHOWN) + ' of ' + n(entries.length) + ' entries are shown. ',
        el('button', { type: 'button', text: 'Show all', on: { click: function () { state.showAll = true; draw(); } } })));
    }
    panel.appendChild(list);
    $view.appendChild(panel);
  }

  // ---- start ----

  window.addEventListener('hashchange', function () {
    state.detail = null;
    state.suggestion = null;
    state.missing = false;
    state.showAll = false;
    if (state.overview) draw();
    window.scrollTo(0, 0);
    refresh();
  });
  document.addEventListener('visibilitychange', refresh);
  setInterval(refresh, REFRESH_MS);
  refresh();
})();
