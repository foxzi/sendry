// The campaign wizard: a step-by-step page over the campaign endpoints
// (POST /campaigns, /campaigns/{id}/section/{row}, /campaigns/{id}/send and,
// when a scheduled launch is changed, /jobs/{id}/schedule). The page is an
// empty shell, everything is built here from window.W2_CONFIG. Translations:
// i18n/campaign-wizard.js (w2.*) and i18n/campaigns.js, i18n/campaign-flow.js
// (cmp.*, cf.sg_*, ab.*).
(function () {
    'use strict';

    var CFG = window.W2_CONFIG;
    var root = document.getElementById('w2');
    if (!CFG || !root) return;

    // How many versions of the email a campaign can have. The server saves
    // two for now (see wizardVariants), so keep this in step with it.
    var MAX_VERSIONS = CFG.maxVersions || 2;
    var LETTERS = 'ABCDEFGH';
    var AB_MIN = 5, AB_MAX = 95;
    var PILOT_MAX = 100;
    var GALLERY_PAGE = 12;

    function t(key, params) { return window.I18n ? I18n.t(key, params) : key; }
    function lang() { return window.I18n ? I18n.getLang() : 'en'; }
    function fmt(n) { return Number(n).toLocaleString(lang() === 'ru' ? 'ru-RU' : 'en-US'); }

    // "1 address", "3 addresses" / "1 адрес", "3 адреса", "5 адресов"
    function plural(n) {
        if (lang() === 'ru') {
            var m10 = n % 10, m100 = n % 100;
            return m10 === 1 && m100 !== 11 ? '1' : m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14) ? '2' : '5';
        }
        return n === 1 ? '1' : '5';
    }
    function addrs(n) { return t('ab.addr_' + plural(n), { n: fmt(n) }); }

    function el(tag, cls, text) {
        var e = document.createElement(tag);
        if (cls) e.className = cls;
        if (text !== undefined && text !== null) e.textContent = text;
        return e;
    }
    function add(parent) {
        for (var i = 1; i < arguments.length; i++) if (arguments[i]) parent.appendChild(arguments[i]);
        return parent;
    }
    function btn(cls, key, fn) {
        var b = el('button', cls, t(key));
        b.type = 'button';
        if (fn) b.addEventListener('click', fn);
        return b;
    }
    function svg(path, cls) {
        var s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
        s.setAttribute('viewBox', '0 0 24 24');
        s.setAttribute('fill', 'none');
        s.setAttribute('stroke', 'currentColor');
        s.setAttribute('stroke-width', '2');
        s.setAttribute('stroke-linecap', 'round');
        s.setAttribute('stroke-linejoin', 'round');
        s.setAttribute('aria-hidden', 'true');
        if (cls) s.setAttribute('class', cls);
        var p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
        p.setAttribute('d', path);
        s.appendChild(p);
        return s;
    }
    var CHECK = 'M5 12.5l4.5 4.5L19 7.5';
    var ALERT = 'M12 3a9 9 0 1 0 0 18a9 9 0 1 0 0-18zM12 8v4M12 16h.01';

    var EMAIL_RE = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

    // ---------- state ----------

    var C = CFG.campaign;
    var S = {
        id: CFG.campaignId || '',
        step: 'sender',
        visited: {},
        errors: {},
        from: { name: C.fromName || '', email: C.fromEmail || '', reply: C.replyTo || '' },
        versions: (CFG.versions || []).map(function (v) { return { templateId: v.templateId, subject: v.subject }; }),
        track: { opens: !!C.trackOpens, clicks: !!C.trackClicks, utm: !!C.addUTM },
        vars: (C.vars || []).map(function (p) { return { k: p.k, v: p.v }; }),
        about: { name: C.name || '', description: C.description || '' },
        listId: CFG.pick.listId || '',
        seg: { on: false, match: 'all', conds: [] },
        segCount: null,   // active addresses that match the segment; null = not known
        segState: 'off',  // off, pick, fill, loading, failed, done
        ab: {
            mode: CFG.pick.ab.on ? 'test' : 'all',
            percent: CFG.pick.ab.percent || 50,
            metric: CFG.pick.ab.metric || '',
            manual: !!CFG.pick.ab.manual,
            days: CFG.pick.ab.days || 0,
            hours: CFG.pick.ab.days || CFG.pick.ab.hours ? CFG.pick.ab.hours : 5
        },
        when: { mode: 'now', at: '' },
        pilot: { on: false, limit: CFG.pick.dryRunLimit || 10 },
        servers: (CFG.pick.servers || []).slice(),
        strategy: CFG.pick.strategy || 'round-robin',
        picker: -1,        // version whose template gallery is open
        gallery: { q: '', folder: '', shown: GALLERY_PAGE },
        preview: { ver: 0, device: 'desktop' },
        testTo: CFG.userEmail || '',
        busy: false,
        saved: {}
    };
    if (!S.versions.length) S.versions.push({ templateId: '', subject: '' });
    if (CFG.pick.segment) {
        try {
            var sg = JSON.parse(CFG.pick.segment);
            if (sg && sg.conditions && sg.conditions.length) {
                S.seg = { on: true, match: sg.match === 'any' ? 'any' : 'all', conds: sg.conditions.map(function (c) {
                    return { field: c.field, op: c.op, key: c.key || '', value: c.value || '' };
                }) };
            }
        } catch (e) { /* no segment */ }
    }

    if (CFG.noPublicURL) { S.track.opens = false; S.track.clicks = false; }
    var SG = null; // window.SendrySegment, taken in init: segment.js loads after this script
    var tplById = {};
    CFG.templates.forEach(function (x) { tplById[x.id] = x; });
    var listById = {};
    CFG.lists.forEach(function (x) { listById[x.id] = x; });

    function isEdit() { return !!S.id; }
    // A scheduled launch being changed (?job=<id>): the page ends in saving it, not in a new run
    var JOB = CFG.job || null;
    if (JOB) {
        S.pilot = { on: !!JOB.dryRun, limit: JOB.dryRunLimit || 10 };
        if (JOB.scheduledAt) {
            var d0 = new Date(JOB.scheduledAt);
            if (!isNaN(d0.getTime())) {
                d0.setMinutes(d0.getMinutes() - d0.getTimezoneOffset());
                S.when = { mode: 'later', at: d0.toISOString().slice(0, 16) };
            }
        }
    }
    function pageUrl(step) {
        return '/campaigns/' + encodeURIComponent(S.id) + '?step=' + step + (JOB ? '&job=' + encodeURIComponent(JOB.id) : '');
    }
    function noTracking() { return !!CFG.noPublicURL; }
    function trackedOpens() { return S.track.opens && !noTracking(); }
    function trackedClicks() { return S.track.clicks && !noTracking(); }
    function hasTracking() { return trackedOpens() || trackedClicks(); }
    function abPossible() { return S.versions.length >= 2; }
    function abActive() { return abPossible() && !S.pilot.on && S.ab.mode === 'test' && hasTracking(); }
    function selectedList() { return listById[S.listId] || null; }

    // The metric follows what is tracked: opens first, else clicks
    function fixMetric() {
        if (S.ab.metric === 'opens' && !trackedOpens()) S.ab.metric = '';
        if (S.ab.metric === 'clicks' && !trackedClicks()) S.ab.metric = '';
        if (!S.ab.metric) S.ab.metric = trackedOpens() ? 'opens' : trackedClicks() ? 'clicks' : '';
    }
    fixMetric();

    // ---------- steps ----------

    var STEP_META = {
        sender: { name: 'w2.s_sender', lead: 'w2.l_sender' },
        letter: { name: 'w2.s_letter', lead: 'w2.l_letter' },
        settings: { name: 'w2.s_settings', lead: 'w2.l_settings' },
        audience: { name: 'w2.s_audience', lead: 'w2.l_audience' },
        ab: { name: 'w2.s_ab', lead: 'w2.l_ab' },
        when: { name: 'w2.s_when', lead: 'w2.l_when' },
        check: { name: 'w2.s_check', lead: 'w2.l_check' }
    };
    var SAVEABLE = { sender: 1, letter: 1, settings: 1 };

    function stepIds() {
        var ids = ['sender', 'letter', 'settings', 'audience'];
        if (abPossible()) ids.push('ab');
        ids.push('when', 'check');
        return ids;
    }
    function stepIndex(id) { return stepIds().indexOf(id); }

    // A step can be opened: the first three always, the rest once the campaign exists
    function canOpen(id) { return isEdit() || SAVEABLE[id] === 1; }

    // ---------- validation: {field: i18n key} ----------

    function validate(id) {
        var e = {};
        if (id === 'sender') {
            if (!S.about.name.trim()) e.name = 'w2.e_name_required';
            var em = S.from.email.trim();
            if (!em) e.from_email = 'w2.e_from_required';
            else if (!EMAIL_RE.test(em)) e.from_email = 'w2.e_from_invalid';
            var rp = S.from.reply.trim();
            if (rp && !EMAIL_RE.test(rp)) e.reply_to = 'w2.e_reply_invalid';
        } else if (id === 'letter') {
            S.versions.forEach(function (v, i) {
                if (!v.templateId) e['tpl' + i] = 'w2.e_tpl_required';
            });
        } else if (id === 'settings') {
            S.vars.forEach(function (p, i) {
                if (!p.k.trim() && p.v.trim()) e['var' + i] = 'w2.e_var_key';
            });
        } else if (id === 'audience') {
            if (!S.listId) e.list = 'w2.e_list_required';
            else if (S.seg.on) {
                if (!S.seg.conds.length) e.segment = 'cf.sg_err_empty';
                else if (!S.seg.conds.every(segComplete)) e.segment = 'cf.sg_err_incomplete';
                else if (S.segState === 'loading') e.segment = 'cf.sg_err_wait';
                else if (S.segState === 'done' && !S.segCount) e.segment = 'cf.sg_err_nobody';
            }
        } else if (id === 'ab') {
            if (abActive()) {
                if (S.ab.percent < AB_MIN || S.ab.percent > AB_MAX) e.percent = 'w2.e_ab_percent';
                if (!S.ab.metric) e.metric = 'w2.e_ab_metric';
                if (!S.ab.manual && !(S.ab.days > 0 || S.ab.hours > 0)) e.wait = 'w2.e_ab_wait';
            }
        } else if (id === 'when') {
            if (S.when.mode === 'later') {
                if (!S.when.at) e.at = 'w2.e_at_required';
                else if (!(new Date(S.when.at).getTime() > Date.now())) e.at = 'w2.e_at_past';
            }
            if (S.pilot.on && !(S.pilot.limit >= 1 && S.pilot.limit <= PILOT_MAX)) e.pilot = 'w2.e_pilot';
            if (!S.servers.length) e.servers = 'w2.e_servers';
        }
        return e;
    }
    function firstKey(o) { for (var k in o) return k; return ''; }
    function isDone(id) {
        return id !== 'check' && !!S.visited[id] && !firstKey(validate(id));
    }

    // ---------- segment ----------

    function segComplete(c) {
        if (c.field === 'var' && !c.key.trim()) return false;
        var kind = SG.valueKind(c.op);
        var v = c.value.trim();
        if (kind === 'none') return true;
        if (kind === 'days') return /^\d+$/.test(v) && +v >= 1 && +v <= 36500;
        if (kind === 'number') return /^[+-]?(\d+([.,]\d*)?|[.,]\d+)([eE][+-]?\d+)?$/.test(v);
        return v !== '';
    }
    function segValue() {
        if (!S.seg.on || !S.seg.conds.length) return null;
        return {
            match: S.seg.match,
            conditions: S.seg.conds.map(function (c) {
                var o = { field: c.field, op: c.op };
                if (c.field === 'var') o.key = c.key.trim();
                if (SG.valueKind(c.op) !== 'none') o.value = c.value.trim();
                return o;
            })
        };
    }
    function segText() {
        var s = segValue();
        return s && S.seg.conds.every(segComplete) ? SG.describe(s) : '';
    }

    var segTimer = null, segSeq = 0, fieldsFor = '';
    function segSync() {
        clearTimeout(segTimer);
        var seq = ++segSeq;
        S.segCount = null;
        var seg = segValue();
        if (!S.seg.on) S.segState = 'off';
        else if (!S.listId) S.segState = 'pick';
        else if (!seg || !S.seg.conds.every(segComplete)) S.segState = 'fill';
        else S.segState = 'loading';
        countChanged();
        if (S.segState !== 'loading') return;
        segTimer = setTimeout(function () {
            fetch('/campaigns/segment/count', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                credentials: 'same-origin',
                body: JSON.stringify({ list_id: S.listId, segment: seg })
            }).then(function (r) {
                return r.json().catch(function () { return {}; }).then(function (d) { return { ok: r.ok, d: d }; });
            }).then(function (res) {
                if (seq !== segSeq) return;
                if (res.ok && typeof res.d.count === 'number') { S.segCount = res.d.count; S.segState = 'done'; }
                else S.segState = 'failed';
                countChanged();
            }).catch(function () {
                if (seq !== segSeq) return;
                S.segState = 'failed';
                countChanged();
            });
        }, 300);
    }

    // Active addresses the send goes to before the pilot limit; null when not known
    function audience() {
        var l = selectedList();
        if (!l) return null;
        if (S.seg.on) return S.segState === 'done' ? S.segCount : null;
        return l.active;
    }
    // The pilot sends to the first recipients only
    function audienceSent() {
        var n = audience();
        if (n === null) return null;
        return S.pilot.on ? Math.min(n, S.pilot.limit || 0) : n;
    }

    // Whatever shows the number of recipients follows the count
    function countChanged() {
        updateRail();
        var cur = S.step;
        if (cur === 'audience' || cur === 'ab' || cur === 'check') refreshLive();
    }

    // ---------- page frame ----------

    var rail = el('nav', 'w2-rail');
    var railList = el('ol', 'w2-steps');
    rail.appendChild(railList);
    var main = el('section', 'w2-main');
    add(root, rail, main);

    var liveFns = []; // redraw the live parts of the current step (counts, bars)
    function refreshLive() { liveFns.forEach(function (f) { f(); }); }

    function railSummary(id) {
        var l;
        switch (id) {
        case 'sender':
            if (!S.from.email.trim()) return '';
            return S.from.name.trim() ? S.from.name.trim() + ' <' + S.from.email.trim() + '>' : S.from.email.trim();
        case 'letter':
            if (!S.versions[0].templateId) return '';
            return S.versions.length > 1 ? t('w2.sum_versions', { n: S.versions.length }) : (tplById[S.versions[0].templateId] || {}).name || '';
        case 'settings':
            var parts = [];
            if (trackedOpens()) parts.push(t('w2.opens'));
            if (trackedClicks()) parts.push(t('w2.clicks'));
            return parts.join(', ');
        case 'audience':
            l = selectedList();
            if (!l) return '';
            var n = audience();
            return l.name + (n !== null ? ', ' + addrs(n) : '');
        case 'ab':
            if (!S.visited.ab) return '';
            return abActive() ? t('w2.sum_ab_test', { p: S.ab.percent }) : t('w2.sum_ab_none');
        case 'when':
            if (!S.visited.when) return '';
            return (S.pilot.on ? t('w2.sum_pilot', { n: S.pilot.limit }) + ', ' : '') + whenText();
        }
        return '';
    }

    function whenText() {
        if (S.when.mode !== 'later' || !S.when.at) return t('cmp.wz_sum_now');
        return new Date(S.when.at).toLocaleString(lang() === 'ru' ? 'ru-RU' : undefined, { dateStyle: 'long', timeStyle: 'short' });
    }

    function renderRail() {
        rail.setAttribute('aria-label', t('w2.steps_aria'));
        railList.textContent = '';
        stepIds().forEach(function (id, i) {
            var li = el('li', 'w2-step');
            var cur = id === S.step, done = isDone(id), open = canOpen(id);
            if (cur) li.classList.add('is-current');
            if (done) li.classList.add('is-done');
            var b = el('button', 'w2-step-btn');
            b.type = 'button';
            b.disabled = !open;
            if (cur) b.setAttribute('aria-current', 'step');
            b.setAttribute('data-step', id);
            var mark = el('span', 'w2-mark');
            if (done && !cur) mark.appendChild(svg(CHECK));
            else mark.textContent = String(i + 1);
            var txt = el('span', 'w2-step-txt');
            txt.appendChild(el('span', 'w2-step-name', t(STEP_META[id].name)));
            var sum = el('span', 'w2-step-sum', railSummary(id));
            sum.setAttribute('data-sum', id);
            txt.appendChild(sum);
            add(b, mark, txt);
            b.addEventListener('click', function () { go(id); });
            li.appendChild(b);
            railList.appendChild(li);
        });
    }
    // Only the summaries and marks, cheap enough to run on every keystroke
    function updateRail() {
        var ids = stepIds();
        if (railList.children.length !== ids.length) { renderRail(); return; }
        ids.forEach(function (id, i) {
            var li = railList.children[i];
            var sum = li.querySelector('[data-sum]');
            if (sum) sum.textContent = railSummary(id);
            var done = isDone(id), cur = id === S.step;
            li.classList.toggle('is-done', done);
            li.querySelector('.w2-step-btn').disabled = !canOpen(id);
            var mark = li.querySelector('.w2-mark');
            mark.textContent = '';
            if (done && !cur) mark.appendChild(svg(CHECK)); else mark.textContent = String(i + 1);
        });
    }

    // ---------- form helpers ----------

    function errEl(name) {
        var s = el('small', 'w2-err');
        s.setAttribute('data-err', name);
        s.setAttribute('role', 'alert');
        showErr(s, S.errors[name]);
        return s;
    }
    function showErr(node, key) {
        node.textContent = key ? t(key) : '';
        node.hidden = !key;
    }
    function clearErr(name) {
        delete S.errors[name];
        var n = main.querySelector('[data-err="' + name + '"]');
        if (n) showErr(n, '');
        var inp = main.querySelector('[data-field="' + name + '"]');
        if (inp) inp.removeAttribute('aria-invalid');
    }
    function field(labelKey, input, helpKey, errName) {
        var f = el('div', 'w2-field');
        var id = 'w2f-' + (errName || Math.random().toString(36).slice(2));
        input.id = id;
        if (errName) input.setAttribute('data-field', errName);
        if (errName && S.errors[errName]) input.setAttribute('aria-invalid', 'true');
        var lab = el('label', 'w2-label', t(labelKey));
        lab.setAttribute('for', id);
        add(f, lab, input);
        if (helpKey) f.appendChild(el('small', 'w2-help', t(helpKey)));
        if (errName) f.appendChild(errEl(errName));
        return f;
    }
    function textInput(value, onInput, opts) {
        var i = el('input', 'input');
        i.type = (opts && opts.type) || 'text';
        i.value = value;
        if (opts && opts.placeholder) i.placeholder = opts.placeholder;
        if (opts && opts.name) i.setAttribute('data-field', opts.name);
        i.addEventListener('input', function () {
            onInput(i.value);
            if (opts && opts.name) clearErr(opts.name);
            updateRail();
        });
        return i;
    }
    function check(labelKey, checked, onChange, helpKey, disabled) {
        var l = el('label', 'w2-check');
        var i = el('input');
        i.type = 'checkbox';
        i.checked = checked;
        i.disabled = !!disabled;
        i.addEventListener('change', function () { onChange(i.checked); });
        var body = el('span', 'w2-check-body');
        body.appendChild(el('span', 'w2-check-t', t(labelKey)));
        if (helpKey) body.appendChild(el('small', 'w2-help', t(helpKey)));
        add(l, i, body);
        return l;
    }
    function group(titleKey, leadKey) {
        var g = el('div', 'w2-group');
        if (titleKey) g.appendChild(el('h3', 'w2-group-t', t(titleKey)));
        if (leadKey) g.appendChild(el('p', 'w2-help', t(leadKey)));
        return g;
    }
    function callout(kind, title, text, extra) {
        var c = el('div', 'w2-callout is-' + kind);
        c.setAttribute('role', kind === 'bad' ? 'alert' : 'status');
        if (title) c.appendChild(el('strong', '', title));
        if (text) c.appendChild(el('span', '', ' ' + text));
        if (extra) c.appendChild(extra);
        return c;
    }
    function link(href, key) {
        var a = el('a', 'w2-link', t(key));
        a.href = href;
        return a;
    }

    // ---------- step 1: sender ----------

    function senderHint() {
        var box = el('div', 'w2-domain');
        function paint() {
            box.textContent = '';
            var from = S.from.email.trim().toLowerCase();
            var at = from.lastIndexOf('@');
            if (at < 1 || !EMAIL_RE.test(from)) return;
            var domain = from.slice(at + 1), p = { domain: domain };
            var d = CFG.domains && CFG.domains[domain];
            var kind, title, text, href, hrefKey;
            if (!d) { kind = 'warn'; title = 'cmp.wz_rdy_dom_unknown'; text = 'cmp.wz_rdy_dom_unknown_d'; href = '/domains'; hrefKey = 'cmp.wz_open_domains'; }
            else if (!d.Deployed) { kind = 'warn'; title = 'cmp.wz_rdy_dom_nodeploy'; text = 'cmp.wz_rdy_dom_nodeploy_d'; href = '/domains'; hrefKey = 'cmp.wz_open_domains'; }
            else if (!d.DKIMEnabled) { kind = 'warn'; title = 'cmp.wz_rdy_dom_nodkim'; text = 'cmp.wz_rdy_dom_nodkim_d'; href = '/dkim'; hrefKey = 'cmp.wz_open_dkim'; }
            else { kind = 'ok'; title = 'cmp.wz_rdy_dom_ok'; text = 'cmp.wz_rdy_dom_ok_d'; }
            var c = callout(kind, t(title, p), t(text));
            if (href && CFG.isAdmin) { c.appendChild(document.createTextNode(' ')); c.appendChild(link(href, hrefKey)); }
            box.appendChild(c);
        }
        paint();
        box._paint = paint;
        return box;
    }

    function stepSender(body) {
        add(body,
            field('w2.f_name', textInput(S.about.name, function (v) { S.about.name = v; var h = document.getElementById('w2-title'); if (isEdit() && v.trim() && h) h.textContent = v; }, { placeholder: t('w2.ph_name'), name: 'name' }), 'w2.h_name', 'name'));
        var ta = el('textarea', 'input');
        ta.rows = 2;
        ta.value = S.about.description;
        ta.addEventListener('input', function () { S.about.description = ta.value; });

        var hint = senderHint();
        var g = el('div', 'w2-grid2');
        add(g,
            field('w2.f_from_name', textInput(S.from.name, function (v) { S.from.name = v; }, { placeholder: t('w2.ph_from_name') }), 'w2.h_from_name', 'from_name'),
            field('w2.f_from_email', textInput(S.from.email, function (v) { S.from.email = v; hint._paint(); }, { type: 'email', placeholder: 'news@example.com', name: 'from_email' }), '', 'from_email'));
        add(body, g, hint,
            field('w2.f_reply', textInput(S.from.reply, function (v) { S.from.reply = v; }, { type: 'email', name: 'reply_to' }), 'w2.h_reply', 'reply_to'),
            field('w2.f_desc', ta, 'w2.h_desc', 'description'));
    }

    // ---------- step 2: letter ----------

    function thumb(id) {
        var box = el('div', 'w2-thumb');
        if (!id) { box.classList.add('is-empty'); return box; }
        var f = document.createElement('iframe');
        f.setAttribute('loading', 'lazy');
        f.setAttribute('tabindex', '-1');
        f.setAttribute('aria-hidden', 'true');
        f.setAttribute('sandbox', '');
        f.src = '/templates/' + encodeURIComponent(id) + '/frame';
        box.appendChild(f);
        return box;
    }
    function fitThumbs(scope) {
        Array.prototype.forEach.call((scope || main).querySelectorAll('.w2-thumb'), function (b) {
            var f = b.firstChild;
            if (!f || !b.clientWidth) return;
            var s = b.clientWidth / 640;
            f.style.transform = 'scale(' + s + ')';
        });
    }

    function versionCard(i) {
        var v = S.versions[i];
        var card = el('div', 'w2-ver');
        card.setAttribute('data-v', String(i + 1));
        var head = el('div', 'w2-ver-head');
        var tag = el('span', 'w2-ver-tag', LETTERS[i]);
        tag.setAttribute('data-v', String(i + 1));
        head.appendChild(tag);
        head.appendChild(el('h3', 'w2-ver-t', S.versions.length > 1 ? t('w2.version_n', { n: LETTERS[i] }) : t('w2.version_one')));
        if (i > 0) {
            var rm = btn('w2-link is-danger w2-push', 'w2.remove_version', function () {
                S.versions.splice(i, 1);
                S.picker = -1;
                S.preview.ver = 0;
                fixMetric();
                renderStep();
                updateRail();
            });
            head.appendChild(rm);
        }
        card.appendChild(head);

        var pick = el('div', 'w2-pick');
        pick.appendChild(thumb(v.templateId));
        var info = el('div', 'w2-pick-info');
        var tpl = tplById[v.templateId];
        info.appendChild(el('div', 'w2-pick-name', tpl ? tpl.name : t('w2.no_template')));
        if (tpl && tpl.folder) info.appendChild(el('div', 'w2-help', tpl.folder));
        if (tpl && !tpl.unsub) info.appendChild(el('div', 'w2-help is-warn', t('cmp.wz_rdy_unsub_no')));
        var open = S.picker === i;
        var pickBtn = btn('btn' + (tpl ? '' : ' btn-primary'), open ? 'w2.close_gallery' : (tpl ? 'w2.change_template' : 'w2.choose_template'), function () {
            S.picker = open ? -1 : i;
            S.gallery = { q: '', folder: '', shown: GALLERY_PAGE };
            renderStep();
        });
        pickBtn.setAttribute('aria-expanded', open ? 'true' : 'false');
        info.appendChild(pickBtn);
        info.appendChild(errEl('tpl' + i));
        pick.appendChild(info);
        card.appendChild(pick);
        if (open) card.appendChild(gallery(i));

        var subj = textInput(v.subject, function (x) { v.subject = x; }, { placeholder: tpl ? tpl.subject : '' });
        card.appendChild(field('w2.f_subject', subj, 'w2.h_subject', 'subject' + i));
        return card;
    }

    function gallery(i) {
        var g = el('div', 'w2-gallery');
        var bar = el('div', 'w2-gal-bar');
        var q = el('input', 'input');
        q.type = 'search';
        q.placeholder = t('cmp.wz_tpl_search');
        q.setAttribute('aria-label', t('cmp.wz_tpl_search'));
        q.value = S.gallery.q;
        bar.appendChild(q);
        g.appendChild(bar);
        var chips = el('div', 'w2-chips');
        chips.setAttribute('role', 'group');
        if (CFG.folders && CFG.folders.length) {
            [''].concat(CFG.folders).forEach(function (f) {
                var c = el('button', 'w2-chip' + (S.gallery.folder === f ? ' is-on' : ''), f || t('cmp.wz_all'));
                c.type = 'button';
                c.setAttribute('aria-pressed', S.gallery.folder === f ? 'true' : 'false');
                c.addEventListener('click', function () { S.gallery.folder = f; S.gallery.shown = GALLERY_PAGE; paintList(); paintChips(); });
                chips.appendChild(c);
            });
            g.appendChild(chips);
        }
        var list = el('div', 'w2-gal-list');
        g.appendChild(list);
        var more = btn('btn w2-gal-more', 'w2.show_more', function () { S.gallery.shown += GALLERY_PAGE; paintList(); });
        g.appendChild(more);

        function paintChips() {
            Array.prototype.forEach.call(chips.children, function (c, k) {
                var f = k === 0 ? '' : CFG.folders[k - 1];
                c.classList.toggle('is-on', S.gallery.folder === f);
                c.setAttribute('aria-pressed', S.gallery.folder === f ? 'true' : 'false');
            });
        }
        function paintList() {
            list.textContent = '';
            var needle = S.gallery.q.trim().toLowerCase();
            var found = CFG.templates.filter(function (x) {
                if (S.gallery.folder && x.folder !== S.gallery.folder) return false;
                return !needle || (x.name + ' ' + x.subject).toLowerCase().indexOf(needle) !== -1;
            });
            if (!CFG.templates.length) list.appendChild(el('p', 'w2-help', t('cmp.wz_no_templates')));
            else if (!found.length) list.appendChild(el('p', 'w2-help', t('cmp.wz_tpl_none_found')));
            found.slice(0, S.gallery.shown).forEach(function (x) {
                var c = el('button', 'w2-tpl' + (x.id === S.versions[i].templateId ? ' is-on' : ''));
                c.type = 'button';
                add(c, thumb(x.id), el('span', 'w2-tpl-name', x.name), el('span', 'w2-tpl-sub', x.subject));
                c.addEventListener('click', function () {
                    var v = S.versions[i];
                    var prev = tplById[v.templateId];
                    // the subject follows the template unless it was edited
                    if (!v.subject.trim() || (prev && v.subject === prev.subject)) v.subject = x.subject;
                    v.templateId = x.id;
                    S.picker = -1;
                    delete S.errors['tpl' + i];
                    renderStep();
                    updateRail();
                });
                list.appendChild(c);
            });
            more.hidden = found.length <= S.gallery.shown;
            fitThumbs(list);
        }
        q.addEventListener('input', function () { S.gallery.q = q.value; S.gallery.shown = GALLERY_PAGE; paintList(); });
        paintList();
        setTimeout(function () { fitThumbs(g); }, 0);
        return g;
    }

    function stepLetter(body) {
        for (var i = 0; i < S.versions.length; i++) body.appendChild(versionCard(i));
        if (S.versions.length < MAX_VERSIONS) {
            var addKey = S.versions.length === 1 ? 'w2.add_second' : 'w2.add_more';
            var a = btn('w2-add', addKey, function () {
                var first = S.versions[0];
                S.versions.push({ templateId: '', subject: '' });
                S.picker = S.versions.length - 1;
                S.gallery = { q: '', folder: '', shown: GALLERY_PAGE };
                if (first.templateId) S.errors = {};
                renderStep();
                updateRail();
            });
            body.appendChild(a);
        } else {
            body.appendChild(el('p', 'w2-help', t('w2.max_versions')));
        }
        if (S.versions.length > 1) body.appendChild(el('p', 'w2-help', t('w2.versions_even')));
    }

    // ---------- step 3: settings ----------

    function stepSettings(body) {
        // tracking
        var g = group('w2.g_tracking');
        if (noTracking()) {
            var more = CFG.isAdmin ? link('/settings/tracking', 'trk.settings_link') : null;
            g.appendChild(callout('warn', t('trk.no_domain'), t('w2.no_domain_track'), more));
        }
        add(g,
            check('w2.t_opens', trackedOpens(), function (v) { S.track.opens = v; fixMetric(); updateRail(); }, 'w2.t_opens_d', noTracking()),
            check('w2.t_clicks', trackedClicks(), function (v) { S.track.clicks = v; fixMetric(); updateRail(); }, 'w2.t_clicks_d', noTracking()),
            check('w2.t_utm', S.track.utm, function (v) { S.track.utm = v; }, 'w2.t_utm_d', false));
        body.appendChild(g);

        // variables
        var vg = group('w2.g_vars', 'w2.g_vars_d');
        var rows = el('div', 'w2-kvs');
        function paintVars() {
            rows.textContent = '';
            S.vars.forEach(function (p, i) {
                var r = el('div', 'w2-kv');
                var k = textInput(p.k, function (x) { p.k = x; clearErr('var' + i); }, { placeholder: t('w2.ph_var_key') });
                k.setAttribute('aria-label', t('w2.ph_var_key'));
                k.setAttribute('data-field', 'var' + i);
                var v = textInput(p.v, function (x) { p.v = x; }, { placeholder: t('w2.ph_var_val') });
                v.setAttribute('aria-label', t('w2.ph_var_val'));
                var del = el('button', 'w2-x', '×');
                del.type = 'button';
                del.setAttribute('aria-label', t('w2.remove_var'));
                del.addEventListener('click', function () { S.vars.splice(i, 1); paintVars(); });
                add(r, k, v, del, errEl('var' + i));
                rows.appendChild(r);
            });
        }
        paintVars();
        vg.appendChild(rows);
        vg.appendChild(btn('w2-add is-small', 'w2.add_var', function () { S.vars.push({ k: '', v: '' }); paintVars(); }));
        body.appendChild(vg);
    }

    // ---------- step 4: audience ----------

    function stepAudience(body) {
        var g = group('w2.g_list');
        var q = el('input', 'input');
        q.type = 'search';
        q.placeholder = t('cmp.cf_list_search');
        q.setAttribute('aria-label', t('cmp.cf_list_search'));
        var lists = el('div', 'w2-lists');
        lists.setAttribute('role', 'radiogroup');
        lists.setAttribute('aria-label', t('w2.g_list'));
        function paintLists() {
            lists.textContent = '';
            var needle = q.value.trim().toLowerCase();
            var shown = 0;
            CFG.lists.forEach(function (l) {
                if (needle && l.name.toLowerCase().indexOf(needle) === -1) return;
                shown++;
                var lab = el('label', 'w2-list' + (l.id === S.listId ? ' is-on' : '') + (!l.active ? ' is-empty' : ''));
                var r = el('input');
                r.type = 'radio';
                r.name = 'w2-list';
                r.value = l.id;
                r.checked = l.id === S.listId;
                r.disabled = !l.active;
                r.addEventListener('change', function () {
                    S.listId = l.id;
                    clearErr('list');
                    paintLists();
                    loadSegFields();
                    segSync();
                });
                var name = el('span', 'w2-list-name', l.name);
                var cnt = el('span', 'w2-list-cnt', l.active ? addrs(l.active) : t('w2.list_empty'));
                add(lab, r, name, cnt);
                lists.appendChild(lab);
            });
            if (!CFG.lists.length) lists.appendChild(el('p', 'w2-help', t('w2.no_lists')));
            else if (!shown) lists.appendChild(el('p', 'w2-help', t('cmp.cf_list_none')));
        }
        // the box scrolls inside; fades at the cut edges and a counter under it
        // show that there is more than what fits
        var box = el('div', 'w2-lists-box');
        box.appendChild(lists);
        var more = el('p', 'w2-lists-more');
        function paintEdges() {
            var over = lists.scrollHeight - lists.clientHeight > 1;
            var up = over && lists.scrollTop > 1;
            var down = over && lists.scrollTop + lists.clientHeight < lists.scrollHeight - 1;
            box.classList.toggle('can-up', up);
            box.classList.toggle('can-down', down);
            var total = lists.querySelectorAll('.w2-list').length;
            more.hidden = !over;
            if (over) more.textContent = t('w2.lists_more_' + plural(total), { n: fmt(total) });
        }
        lists.addEventListener('scroll', paintEdges, { passive: true });
        q.addEventListener('input', function () { paintLists(); lists.scrollTop = 0; paintEdges(); });
        if (CFG.lists.length > 6) g.appendChild(q);
        g.appendChild(box);
        g.appendChild(more);
        g.appendChild(errEl('list'));
        paintLists();
        liveFns.push(paintEdges);
        body.appendChild(g);

        // segment
        var sg = group('');
        sg.appendChild(check('cmp.cf_segm_on', S.seg.on, function (v) {
            S.seg.on = v;
            if (v && !S.seg.conds.length) S.seg.conds.push({ field: 'added', op: 'last_days', key: '', value: '' });
            clearErr('segment');
            renderStep();
            loadSegFields();
            segSync();
        }, 'cmp.cf_segm_help', false));
        if (S.seg.on) sg.appendChild(segmentBox());
        sg.appendChild(errEl('segment'));
        body.appendChild(sg);

        // how many get it
        var big = el('div', 'w2-count');
        var num = el('div', 'w2-count-n');
        var cap = el('div', 'w2-count-t');
        add(big, num, cap);
        body.appendChild(big);
        liveFns.push(function () {
            var n = audience();
            var l = selectedList();
            if (S.segState === 'loading') { num.textContent = '…'; cap.textContent = t('cf.sg_counting'); big.classList.remove('is-none'); return; }
            if (n === null) {
                num.textContent = '—';
                cap.textContent = !l ? t('w2.count_pick') : S.segState === 'failed' ? t('cf.sg_count_failed') : t('cf.sg_fill');
                big.classList.remove('is-none');
                return;
            }
            num.textContent = fmt(n);
            cap.textContent = n === 0 ? t('cf.sg_count_none') : t('w2.cnt_' + plural(n));
            big.classList.toggle('is-none', n === 0);
        });
        refreshLive();
        loadSegFields();
    }

    function segmentBox() {
        var box = el('div', 'w2-segm');
        var m = el('div', 'w2-segm-match');
        var sel = el('select', 'input');
        [['all', 'cmp.cf_segm_all'], ['any', 'cmp.cf_segm_any']].forEach(function (o) {
            var op = el('option', '', t(o[1]));
            op.value = o[0];
            sel.appendChild(op);
        });
        sel.value = S.seg.match;
        sel.setAttribute('aria-label', t('cmp.cf_segm_match_pre'));
        sel.addEventListener('change', function () { S.seg.match = sel.value; segSync(); });
        add(m, el('span', '', t('cmp.cf_segm_match_pre')), sel, el('span', '', t('cmp.cf_segm_match_post')));
        box.appendChild(m);

        var conds = el('div', 'w2-conds');
        function paint() {
            conds.textContent = '';
            S.seg.conds.forEach(function (c, i) { conds.appendChild(condRow(c, i, paint)); });
        }
        paint();
        box.appendChild(conds);
        box.appendChild(btn('w2-add is-small', 'cmp.cf_segm_add', function () {
            S.seg.conds.push({ field: 'added', op: 'last_days', key: '', value: '' });
            paint();
            segSync();
        }));
        var tags = el('datalist'); tags.id = 'w2-segm-tags';
        var vars = el('datalist'); vars.id = 'w2-segm-vars';
        add(box, tags, vars);
        return box;
    }

    function option(value, text) {
        var o = el('option', '', text);
        o.value = value;
        return o;
    }

    function condRow(c, i, repaint) {
        var row = el('div', 'w2-cond');
        var field = el('select', 'input');
        SG.ORDER.forEach(function (f) { field.appendChild(option(f, t('cf.sg_f_' + f))); });
        field.value = c.field;
        field.setAttribute('aria-label', t('cf.sg_field'));
        var key = el('input', 'input');
        key.placeholder = t('cf.sg_key');
        key.setAttribute('aria-label', t('cf.sg_key'));
        key.setAttribute('list', 'w2-segm-vars');
        key.value = c.key;
        key.hidden = c.field !== 'var';
        var op = el('select', 'input');
        SG.FIELDS[c.field].forEach(function (o) { op.appendChild(option(o, t('cf.sg_o_' + o))); });
        op.value = c.op;
        op.setAttribute('aria-label', t('cf.sg_op'));
        var kind = SG.valueKind(c.op);
        var val = el('input', 'input');
        val.type = kind === 'days' ? 'number' : kind === 'date' ? 'date' : 'text';
        if (kind === 'days') { val.min = '1'; val.max = '36500'; }
        val.value = c.value;
        val.hidden = kind === 'none';
        var ph = kind === 'days' ? t('cf.sg_ph_days') : c.field === 'tag' ? t('cf.sg_ph_tag') : t('cf.sg_ph_value');
        if (kind !== 'date') val.placeholder = ph;
        val.setAttribute('aria-label', ph);
        if (c.field === 'tag') val.setAttribute('list', 'w2-segm-tags');
        var del = el('button', 'w2-x', '×');
        del.type = 'button';
        del.setAttribute('aria-label', t('cf.sg_del'));

        field.addEventListener('change', function () {
            c.field = field.value;
            if (SG.FIELDS[c.field].indexOf(c.op) === -1) c.op = SG.FIELDS[c.field][0];
            c.value = ''; c.key = c.field === 'var' ? c.key : '';
            repaint(); segSync();
        });
        op.addEventListener('change', function () {
            if (SG.valueKind(op.value) !== SG.valueKind(c.op)) c.value = '';
            c.op = op.value;
            repaint(); segSync();
        });
        key.addEventListener('input', function () { c.key = key.value; segSync(); });
        val.addEventListener('input', function () { c.value = val.value; clearErr('segment'); segSync(); });
        del.addEventListener('click', function () { S.seg.conds.splice(i, 1); repaint(); segSync(); });
        add(row, field, key, op, val, del);
        return row;
    }

    // Tags and variable names of the list, offered in the condition fields
    function loadSegFields() {
        if (!S.seg.on || !S.listId || S.listId === fieldsFor) return;
        var id = S.listId;
        fieldsFor = id;
        fetch('/recipients/' + encodeURIComponent(id) + '/segment-fields', { credentials: 'same-origin' })
            .then(function (r) { return r.ok ? r.json() : null; })
            .then(function (d) {
                if (!d || id !== S.listId) return;
                [['w2-segm-tags', d.tags], ['w2-segm-vars', d.variables]].forEach(function (p) {
                    var dl = document.getElementById(p[0]);
                    if (!dl) return;
                    dl.textContent = '';
                    (p[1] || []).forEach(function (x) { dl.appendChild(option(x, '')); });
                });
            }).catch(function () { fieldsFor = ''; });
    }

    // ---------- step 5: A/B test ----------

    function pctNum(n) { return Math.round(n * 10) / 10; }

    // The whole audience as a bar: test versions, the hatched part for the winner
    function audienceBar(paintOut) {
        var wrap = el('div', 'w2-aud');
        var caps = el('div', 'w2-aud-caps');
        var track = el('div', 'w2-aud-track');
        var bar = el('div', 'w2-aud-bar');
        bar.setAttribute('aria-hidden', 'true');
        track.appendChild(bar);
        var handle = el('span', 'w2-aud-handle');
        handle.setAttribute('aria-hidden', 'true');
        var range = el('input', 'w2-aud-range');
        range.type = 'range';
        range.min = String(AB_MIN); range.max = String(AB_MAX); range.step = '1';
        range.value = String(S.ab.percent);
        range.setAttribute('aria-label', t('ab.test_part_aria'));
        add(track, handle, range);
        var line = el('p', 'w2-aud-line');
        add(wrap, caps, track, line);

        function paint() {
            var n = audience();
            var vers = S.versions.length;
            var pct = S.ab.percent;
            var test = n === null ? null : Math.round(n * pct / 100);
            var rest = n === null ? null : n - test;
            bar.textContent = '';
            caps.textContent = '';
            var per = test === null ? null : Math.floor(test / vers);
            for (var i = 0; i < vers; i++) {
                var s = el('span', 'w2-aud-seg');
                s.setAttribute('data-v', String(i + 1));
                s.style.flex = String(pct / vers);
                s.appendChild(document.createTextNode(LETTERS[i]));
                if (per !== null) s.appendChild(el('small', '', fmt(per)));
                bar.appendChild(s);
            }
            var r = el('span', 'w2-aud-seg is-rest');
            r.style.flex = String(100 - pct);
            r.appendChild(document.createTextNode(t('w2.winner')));
            if (rest !== null) r.appendChild(el('small', '', fmt(rest)));
            bar.appendChild(r);
            handle.style.left = pct + '%';
            add(caps,
                el('span', '', test === null ? t('ab.cap_test', { p: pct, a: '' }).replace(/,\s*$/, '') : t('ab.cap_test', { p: pctNum(pct), a: addrs(test) })),
                el('span', '', rest === null ? '' : t('ab.cap_rest', { p: pctNum(100 - pct), n: addrs(rest) })));
            if (test !== null) {
                var names = LETTERS.slice(0, vers).split('').join(', ');
                line.textContent = t('ab.line_test', { v: names, a: addrs(per), n: addrs(rest) });
            } else line.textContent = '';
            if (paintOut) paintOut();
        }
        function setPct(v) {
            v = Math.min(AB_MAX, Math.max(AB_MIN, Math.round(v)));
            if (v === S.ab.percent) return;
            S.ab.percent = v;
            range.value = String(v);
            clearErr('percent');
            paint();
            updateRail();
        }
        // keyboard goes through the hidden range; the mouse drags along the bar itself,
        // so the handle stays under the pointer instead of the native thumb's offset
        range.addEventListener('input', function () { setPct(parseInt(range.value, 10) || 50); });
        function fromPointer(e) {
            var r = track.getBoundingClientRect();
            if (r.width > 0) setPct((e.clientX - r.left) / r.width * 100);
        }
        track.addEventListener('pointerdown', function (e) {
            if (e.button !== 0 || wrap.classList.contains('is-all')) return;
            e.preventDefault();
            range.focus({ preventScroll: true });
            track.setPointerCapture(e.pointerId);
            fromPointer(e);
        });
        track.addEventListener('pointermove', function (e) {
            if (track.hasPointerCapture(e.pointerId)) fromPointer(e);
        });
        liveFns.push(paint);
        paint();
        return wrap;
    }

    function allBar() {
        var wrap = el('div', 'w2-aud is-all');
        var n = audience();
        var vers = S.versions.length;
        var caps = el('div', 'w2-aud-caps');
        caps.appendChild(el('span', '', n === null ? '' : t('ab.cap_all', { a: addrs(n) })));
        var bar = el('div', 'w2-aud-bar');
        bar.setAttribute('aria-hidden', 'true');
        var per = n === null ? null : Math.floor(n / vers);
        for (var i = 0; i < vers; i++) {
            var s = el('span', 'w2-aud-seg');
            s.setAttribute('data-v', String(i + 1));
            s.style.flex = '1';
            s.appendChild(document.createTextNode(LETTERS[i]));
            if (per !== null) s.appendChild(el('small', '', fmt(per)));
            bar.appendChild(s);
        }
        var line = el('p', 'w2-aud-line', per === null ? t('ab.st_all') : t('ab.line_all', { a: addrs(per) }));
        add(wrap, caps, bar, line);
        return wrap;
    }

    function stepAB(body) {
        if (!abPossible()) { body.appendChild(callout('info', '', t('w2.ab_need_two'))); return; }

        if (S.pilot.on) {
            body.appendChild(callout('info', t('w2.ab_pilot_t'), t('w2.ab_pilot_d')));
            return;
        }
        if (!hasTracking()) {
            var acts = el('div', 'w2-callout-act');
            if (noTracking()) {
                if (CFG.isAdmin) acts.appendChild(link('/settings/tracking', 'trk.settings_link'));
                body.appendChild(callout('warn', t('ab.nodomain_t'), t('w2.ab_nodomain_d'), acts));
            } else {
                acts.appendChild(btn('btn btn-primary', 'w2.ab_enable', function () {
                    S.track.opens = true;
                    fixMetric();
                    go('settings');
                }));
                body.appendChild(callout('warn', t('ab.notrack_t'), t('w2.ab_notrack_d'), acts));
            }
            body.appendChild(el('p', 'w2-help', t('w2.ab_all_instead')));
            body.appendChild(allBar());
            return;
        }

        // mode
        var modes = el('div', 'w2-modes');
        modes.setAttribute('role', 'radiogroup');
        [['test', 'ab.mode_test', 'ab.mode_test_d'], ['all', 'ab.mode_all', 'ab.mode_all_d']].forEach(function (m) {
            var lab = el('label', 'w2-mode' + (S.ab.mode === m[0] ? ' is-on' : ''));
            var r = el('input');
            r.type = 'radio'; r.name = 'w2-ab-mode'; r.value = m[0];
            r.checked = S.ab.mode === m[0];
            r.addEventListener('change', function () { S.ab.mode = m[0]; renderStep(); updateRail(); });
            var b = el('span', 'w2-mode-b');
            add(b, el('b', '', t(m[1])), el('small', '', t(m[2])));
            add(lab, r, b);
            modes.appendChild(lab);
        });
        body.appendChild(modes);

        if (S.ab.mode === 'all') { body.appendChild(allBar()); return; }

        // test part
        var g = group('w2.g_ab_part');
        g.appendChild(audienceBar());
        g.appendChild(el('small', 'w2-help', t('ab.aud_help')));
        g.appendChild(errEl('percent'));
        body.appendChild(g);

        // winner
        var wg = group('w2.g_ab_winner');
        var mets = el('div', 'w2-seg-ctl');
        mets.setAttribute('role', 'radiogroup');
        [['opens', 'w2.by_opens', trackedOpens()], ['clicks', 'w2.by_clicks', trackedClicks()]].forEach(function (m) {
            var lab = el('label', 'w2-seg-opt' + (S.ab.metric === m[0] ? ' is-on' : '') + (m[2] ? '' : ' is-off'));
            var r = el('input');
            r.type = 'radio'; r.name = 'w2-ab-metric'; r.value = m[0];
            r.checked = S.ab.metric === m[0]; r.disabled = !m[2];
            r.addEventListener('change', function () { S.ab.metric = m[0]; clearErr('metric'); renderStep(); });
            add(lab, r, el('span', '', t(m[1])));
            mets.appendChild(lab);
        });
        wg.appendChild(mets);
        if (!trackedOpens() || !trackedClicks()) wg.appendChild(el('small', 'w2-help', t('w2.ab_metric_only')));
        wg.appendChild(errEl('metric'));
        body.appendChild(wg);

        var dg = group('w2.g_ab_decide');
        var dm = el('div', 'w2-seg-ctl');
        [[false, 'w2.decide_auto'], [true, 'w2.decide_manual']].forEach(function (m) {
            var lab = el('label', 'w2-seg-opt' + (S.ab.manual === m[0] ? ' is-on' : ''));
            var r = el('input');
            r.type = 'radio'; r.name = 'w2-ab-decide';
            r.checked = S.ab.manual === m[0];
            r.addEventListener('change', function () { S.ab.manual = m[0]; clearErr('wait'); renderStep(); });
            add(lab, r, el('span', '', t(m[1])));
            dm.appendChild(lab);
        });
        dg.appendChild(dm);
        if (!S.ab.manual) {
            var w = el('div', 'w2-wait');
            var d = numInput(S.ab.days, 0, 30, function (v) { S.ab.days = v; clearErr('wait'); });
            var h = numInput(S.ab.hours, 0, 23, function (v) { S.ab.hours = v; clearErr('wait'); });
            d.setAttribute('aria-label', t('w2.days'));
            h.setAttribute('aria-label', t('w2.hours'));
            add(w, el('span', '', t('w2.wait_after')), d, el('span', '', t('w2.days')), h, el('span', '', t('w2.hours')));
            dg.appendChild(w);
            dg.appendChild(el('small', 'w2-help', t('w2.wait_help')));
        } else {
            dg.appendChild(el('small', 'w2-help', t('w2.manual_help')));
        }
        dg.appendChild(errEl('wait'));
        body.appendChild(dg);
    }

    function numInput(value, min, max, onChange) {
        var i = el('input', 'input w2-num');
        i.type = 'number';
        i.min = String(min); i.max = String(max);
        i.value = String(value);
        i.addEventListener('input', function () {
            var n = parseInt(i.value, 10);
            onChange(isNaN(n) ? 0 : n);
            updateRail();
        });
        return i;
    }

    // ---------- step 6: when ----------

    var tzName = '';
    try { tzName = Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch (e) { /* keep empty */ }
    function tzLabel() {
        var off = -new Date().getTimezoneOffset();
        var sign = off >= 0 ? '+' : '-';
        var hh = String(Math.floor(Math.abs(off) / 60)).padStart(2, '0');
        var mm = String(Math.abs(off) % 60).padStart(2, '0');
        return (tzName ? tzName + ' ' : '') + '(UTC' + sign + hh + ':' + mm + ')';
    }

    function stepWhen(body) {
        var g = group('w2.g_when');
        var seg = el('div', 'w2-seg-ctl');
        seg.setAttribute('role', 'radiogroup');
        var later = el('div', 'w2-later');
        [['now', 'cmp.wz_now'], ['later', 'cmp.wz_later']].forEach(function (m) {
            var lab = el('label', 'w2-seg-opt' + (S.when.mode === m[0] ? ' is-on' : ''));
            var r = el('input');
            r.type = 'radio'; r.name = 'w2-when'; r.value = m[0];
            r.checked = S.when.mode === m[0];
            r.addEventListener('change', function () {
                S.when.mode = m[0];
                clearErr('at');
                Array.prototype.forEach.call(seg.children, function (c) { c.classList.toggle('is-on', c.firstChild.checked); });
                later.hidden = m[0] !== 'later';
                updateRail();
            });
            add(lab, r, el('span', '', t(m[1])));
            seg.appendChild(lab);
        });
        g.appendChild(seg);
        var at = el('input', 'input w2-at');
        at.type = 'datetime-local';
        at.value = S.when.at;
        at.addEventListener('input', function () { S.when.at = at.value; clearErr('at'); updateRail(); });
        if (!S.when.at) {
            var soon = new Date(Date.now() + 3600 * 1000);
            soon.setMinutes(0, 0, 0);
            soon.setMinutes(soon.getMinutes() - soon.getTimezoneOffset());
            at.min = soon.toISOString().slice(0, 16);
        }
        later.hidden = S.when.mode !== 'later';
        add(later, field('w2.f_when_at', at, '', 'at'), el('small', 'w2-help', t('cmp.time_zone') + ': ' + tzLabel()));
        g.appendChild(later);
        body.appendChild(g);

        // pilot (fixed when a launch is created, so not offered for a scheduled one)
        var pg = group('');
        var pilotBox = el('div', 'w2-pilot');
        var lim = numInput(S.pilot.limit, 1, PILOT_MAX, function (v) { S.pilot.limit = v; clearErr('pilot'); });
        lim.setAttribute('aria-label', t('cmp.wz_pilot_n'));
        add(pilotBox, el('span', '', t('cmp.wz_pilot_n')), lim);
        pilotBox.hidden = !S.pilot.on;
        pg.appendChild(check('cmp.wz_pilot', S.pilot.on, function (v) {
            S.pilot.on = v;
            pilotBox.hidden = !v;
            clearErr('pilot');
            updateRail();
        }, 'cmp.wz_pilot_help', false));
        pg.appendChild(pilotBox);
        pg.appendChild(errEl('pilot'));
        if (!JOB) body.appendChild(pg);

        // servers
        var det = el('details', 'w2-more');
        if (S.errors.servers) det.open = true;
        det.appendChild(el('summary', '', t('w2.more_settings')));
        var inner = el('div', 'w2-more-body');
        var sg = group('cmp.wz_servers');
        if (!CFG.servers.length) sg.appendChild(el('p', 'w2-help', t('cmp.no_servers')));
        CFG.servers.forEach(function (s) {
            var l = check('', S.servers.indexOf(s.name) !== -1, function (v) {
                var k = S.servers.indexOf(s.name);
                if (v && k === -1) S.servers.push(s.name);
                if (!v && k !== -1) S.servers.splice(k, 1);
                clearErr('servers');
            }, '', false);
            var tt = l.querySelector('.w2-check-t');
            tt.textContent = s.name;
            if (s.env) tt.appendChild(el('span', 'badge badge-' + s.env, s.env));
            sg.appendChild(l);
        });
        sg.appendChild(errEl('servers'));
        inner.appendChild(sg);
        var strat = el('select', 'input');
        [['round-robin', 'cmp.wz_strategy_rr'], ['random', 'cmp.wz_strategy_random'], ['weighted', 'cmp.wz_strategy_weighted']].forEach(function (o) { strat.appendChild(option(o[0], t(o[1]))); });
        strat.value = S.strategy;
        strat.addEventListener('change', function () { S.strategy = strat.value; });
        inner.appendChild(field('cmp.wz_strategy', strat, '', 'strategy'));
        det.appendChild(inner);
        body.appendChild(det);
    }

    // ---------- step 7: check and send ----------

    function variantInfo(i) {
        var v = S.versions[i] || S.versions[0];
        var tpl = tplById[v.templateId] || {};
        return { id: v.templateId, subject: v.subject.trim() || tpl.subject || '', tpl: tpl };
    }

    function varsJSON() {
        var o = {};
        S.vars.forEach(function (p) { if (p.k.trim()) o[p.k.trim()] = p.v; });
        return Object.keys(o).length ? JSON.stringify(o) : '';
    }

    function recapRow(dl, label, value, note) {
        dl.appendChild(el('dt', '', label));
        var dd = el('dd', '', value);
        if (note) dd.appendChild(el('small', 'w2-help', note));
        dl.appendChild(dd);
    }

    function recap() {
        var dl = el('dl', 'w2-recap');
        var from = S.from.name.trim() ? S.from.name.trim() + ' <' + S.from.email.trim() + '>' : S.from.email.trim();
        recapRow(dl, t('w2.f_name'), S.about.name.trim());
        recapRow(dl, t('w2.r_from'), from, S.from.reply.trim() ? t('w2.r_reply', { to: S.from.reply.trim() }) : '');
        S.versions.forEach(function (v, i) {
            var info = variantInfo(i);
            recapRow(dl, S.versions.length > 1 ? t('w2.version_n', { n: LETTERS[i] }) : t('w2.s_letter'), info.subject, info.tpl.name || '');
        });
        var tr = [];
        if (trackedOpens()) tr.push(t('w2.opens'));
        if (trackedClicks()) tr.push(t('w2.clicks'));
        if (S.track.utm) tr.push('UTM');
        recapRow(dl, t('w2.g_tracking'), tr.length ? tr.join(', ') : t('w2.t_none'));
        var l = selectedList();
        var n = audience();
        var sent = audienceSent();
        var aud = l ? l.name : '—';
        var note = [];
        if (segText()) note.push(t('cf.sg_segment', { text: segText() }));
        if (sent !== null) note.push(S.pilot.on ? t('w2.r_pilot_n', { n: addrs(sent) }) : addrs(n));
        recapRow(dl, t('w2.s_audience'), aud, note.join('. '));
        if (abPossible()) {
            var abText = S.pilot.on ? t('w2.sum_ab_none') : abActive()
                ? t('w2.r_ab_test', { p: S.ab.percent, m: t(S.ab.metric === 'clicks' ? 'ab.by_clicks' : 'ab.by_opens') })
                : t('ab.mode_all');
            var abNote = abActive() ? (S.ab.manual ? t('w2.r_ab_manual') : t('w2.r_ab_auto', { d: S.ab.days, h: S.ab.hours })) : '';
            recapRow(dl, t('w2.s_ab'), abText, abNote);
        }
        recapRow(dl, t('w2.s_when'), whenText() + (S.when.mode === 'later' ? ' (' + tzLabel() + ')' : ''), S.pilot.on ? t('w2.sum_pilot', { n: S.pilot.limit }) : '');
        recapRow(dl, t('cmp.wz_servers'), S.servers.join(', ') || '—');
        return dl;
    }

    function readiness() {
        var box = el('div', 'w2-ready');
        function row(kind, title, text, extra) {
            var r = el('div', 'w2-ready-row is-' + kind);
            r.appendChild(svg(kind === 'ok' ? CHECK : ALERT, 'w2-ready-i'));
            var b = el('div', 'w2-ready-b');
            b.appendChild(el('b', '', title));
            if (text) b.appendChild(el('small', '', text));
            if (extra && CFG.isAdmin) b.appendChild(extra);
            r.appendChild(b);
            box.appendChild(r);
        }
        var allUnsub = S.versions.every(function (v) { return (tplById[v.templateId] || {}).unsub; });
        if (!allUnsub) row('warn', t('cmp.wz_rdy_unsub_no'), t('cmp.wz_rdy_unsub_no_d'));
        else if (CFG.noPublicURL) row('warn', t('cmp.wz_rdy_unsub_cut'), t('cmp.wz_rdy_unsub_cut_d'));
        else row('ok', t('cmp.wz_rdy_unsub_ok'));
        if (!CFG.noPublicURL) row('ok', t('cmp.wz_rdy_proxy_ok'));
        else row('warn', t('cmp.wz_rdy_proxy_no'), t('cmp.wz_rdy_proxy_no_d'), link('/settings/tracking', 'trk.settings_link'));
        var from = S.from.email.trim().toLowerCase();
        var at = from.lastIndexOf('@');
        if (at > 0) {
            var domain = from.slice(at + 1), p = { domain: domain };
            var d = CFG.domains && CFG.domains[domain];
            if (!d) row('warn', t('cmp.wz_rdy_dom_unknown', p), t('cmp.wz_rdy_dom_unknown_d'), link('/domains', 'cmp.wz_open_domains'));
            else if (!d.Deployed) row('warn', t('cmp.wz_rdy_dom_nodeploy', p), t('cmp.wz_rdy_dom_nodeploy_d'), link('/domains', 'cmp.wz_open_domains'));
            else if (!d.DKIMEnabled) row('warn', t('cmp.wz_rdy_dom_nodkim', p), t('cmp.wz_rdy_dom_nodkim_d'), link('/dkim', 'cmp.wz_open_dkim'));
            else row('ok', t('cmp.wz_rdy_dom_ok', p), t('cmp.wz_rdy_dom_ok_d'));
        }
        return box;
    }

    var previewCache = {}, previewSeq = 0;

    function previewBlock() {
        var g = group('w2.g_preview');
        var bar = el('div', 'w2-pv-bar');
        if (S.versions.length > 1) {
            var vs = el('div', 'w2-seg-ctl');
            S.versions.forEach(function (v, i) {
                var b = el('button', 'w2-seg-opt' + (S.preview.ver === i ? ' is-on' : ''), LETTERS[i]);
                b.type = 'button';
                b.addEventListener('click', function () { S.preview.ver = i; renderStep(); });
                vs.appendChild(b);
            });
            bar.appendChild(vs);
        }
        var dev = el('div', 'w2-seg-ctl w2-push');
        [['desktop', 'w2.pv_desktop'], ['phone', 'w2.pv_phone']].forEach(function (d) {
            var b = el('button', 'w2-seg-opt' + (S.preview.device === d[0] ? ' is-on' : ''), t(d[1]));
            b.type = 'button';
            b.addEventListener('click', function () { S.preview.device = d[0]; stage.classList.toggle('is-phone', d[0] === 'phone'); Array.prototype.forEach.call(dev.children, function (c, k) { c.classList.toggle('is-on', ['desktop', 'phone'][k] === d[0]); }); });
            dev.appendChild(b);
        });
        bar.appendChild(dev);
        g.appendChild(bar);
        var info = variantInfo(S.preview.ver);
        g.appendChild(el('div', 'w2-pv-subject', info.subject));
        var stage = el('div', 'w2-pv-stage' + (S.preview.device === 'phone' ? ' is-phone' : ''));
        var msg = el('p', 'w2-help w2-pv-msg');
        var frame = el('iframe', 'w2-pv-frame');
        frame.setAttribute('sandbox', '');
        frame.setAttribute('title', t('w2.g_preview'));
        add(stage, msg, frame);
        g.appendChild(stage);

        var vars = varsJSON();
        var key = info.id + '|' + vars;
        if (!info.id) { msg.textContent = t('w2.no_template'); }
        else if (previewCache[key] !== undefined) frame.srcdoc = previewCache[key];
        else {
            var seq = ++previewSeq;
            msg.textContent = t('cmp.wz_loading');
            fetch('/campaigns/wizard/preview', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                credentials: 'same-origin',
                body: JSON.stringify({ template_id: info.id, variables: vars })
            }).then(function (r) {
                if (!r.ok) return r.text().then(function (x) { throw new Error(x); });
                return r.text();
            }).then(function (html) {
                if (window.SendryPreview) html = SendryPreview.stripWrapperDarkModeCSS(html);
                previewCache[key] = html;
                if (seq !== previewSeq) return;
                msg.textContent = '';
                frame.srcdoc = html;
            }).catch(function (err) {
                if (seq !== previewSeq) return;
                msg.textContent = (err && err.message) || t('cmp.wz_preview_failed');
                msg.classList.add('is-bad');
            });
        }
        return g;
    }

    function testBlock() {
        var g = group('cmp.wz_test');
        var row = el('div', 'w2-test');
        var to = el('input', 'input');
        to.type = 'email';
        to.value = S.testTo;
        to.setAttribute('aria-label', t('cmp.wz_test_to'));
        to.addEventListener('input', function () { S.testTo = to.value; });
        var res = el('p', 'w2-help w2-test-res');
        res.setAttribute('role', 'status');
        var send = btn('btn', 'cmp.wz_test_send', function () {
            var addr = S.testTo.trim();
            if (!EMAIL_RE.test(addr)) { res.textContent = t('w2.e_test_to'); res.className = 'w2-help w2-test-res is-bad'; return; }
            var info = variantInfo(S.preview.ver);
            send.disabled = true;
            res.className = 'w2-help w2-test-res';
            res.textContent = t('cmp.wz_test_sending');
            fetch('/campaigns/wizard/test', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                credentials: 'same-origin',
                body: JSON.stringify({
                    template_id: info.id, subject: info.subject,
                    from_email: S.from.email.trim(), from_name: S.from.name.trim(), reply_to: S.from.reply.trim(),
                    variables: varsJSON(), server: S.servers[0] || '', to: addr
                })
            }).then(function (r) {
                return r.json().catch(function () { return {}; }).then(function (d) { return { ok: r.ok, d: d }; });
            }).then(function (r2) {
                if (r2.ok && r2.d.ok) { res.textContent = t('cmp.wz_test_ok', { to: addr }); res.className = 'w2-help w2-test-res is-ok'; }
                else { res.textContent = r2.d.error || t('cmp.wz_test_failed'); res.className = 'w2-help w2-test-res is-bad'; }
            }).catch(function () {
                res.textContent = t('cmp.wz_test_failed'); res.className = 'w2-help w2-test-res is-bad';
            }).then(function () { send.disabled = false; });
        });
        add(row, to, send);
        add(g, row, res);
        return g;
    }

    function sendLabelKey() {
        if (JOB) return 'w2.save';
        if (S.pilot.on) return 'w2.send_pilot';
        return S.when.mode === 'later' ? 'w2.schedule' : 'w2.send';
    }

    var sendError = '';
    var sendBtnRef = null;

    function stepCheck(body) {
        // incomplete steps are named here, so nothing fails silently on the last button
        var problems = [];
        stepIds().forEach(function (id) {
            if (id === 'check') return;
            var e = validate(id);
            if (firstKey(e)) problems.push(id);
        });
        if (problems.length) {
            var c = el('div', 'w2-callout is-bad');
            c.setAttribute('role', 'alert');
            c.appendChild(el('strong', '', t('w2.fix_first')));
            var ul = el('div', 'w2-fix');
            problems.forEach(function (id) {
                var b = el('button', 'w2-link', t(STEP_META[id].name));
                b.type = 'button';
                b.addEventListener('click', function () { go(id, true); });
                ul.appendChild(b);
            });
            c.appendChild(ul);
            body.appendChild(c);
        }
        body.appendChild(recap());
        body.appendChild(previewBlock());
        body.appendChild(testBlock());
        var rg = group('w2.g_ready');
        rg.appendChild(readiness());
        body.appendChild(rg);
    }

    // ---------- saving ----------

    function post(url, params) {
        return fetch(url, {
            method: 'POST',
            headers: { 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' },
            credentials: 'same-origin',
            body: params.toString()
        }).then(function (r) {
            return r.json().catch(function () { return {}; }).then(function (d) {
                if (!r.ok) throw new Error(d.error || t('w2.e_request'));
                return d;
            });
        });
    }

    function fromParams() {
        var p = new URLSearchParams();
        p.set('from_name', S.from.name.trim());
        p.set('from_email', S.from.email.trim());
        p.set('reply_to', S.from.reply.trim());
        return p;
    }
    function contentParams() {
        var p = new URLSearchParams();
        p.set('template_id', S.versions[0].templateId);
        p.set('subject', S.versions[0].subject);
        // the server takes the versions as A and B (see wizardVariants)
        if (S.versions.length > 1) {
            p.set('ab_enabled', '1');
            p.set('template_id_b', S.versions[1].templateId);
            p.set('subject_b', S.versions[1].subject);
        }
        return p;
    }
    function varsParams() {
        var p = new URLSearchParams();
        p.set('variables', varsJSON());
        return p;
    }
    function trackParams() {
        var p = new URLSearchParams();
        if (S.track.opens) p.set('track_opens', '1');
        if (S.track.clicks) p.set('track_clicks', '1');
        if (S.track.utm) p.set('add_utm', '1');
        return p;
    }
    function aboutParams() {
        var p = new URLSearchParams();
        p.set('name', S.about.name.trim());
        p.set('description', S.about.description);
        return p;
    }

    var SECTIONS = [
        { row: 'from', step: 'sender', params: fromParams },
        { row: 'content', step: 'letter', params: contentParams },
        { row: 'vars', step: 'settings', params: varsParams },
        { row: 'track', step: 'settings', params: trackParams },
        { row: 'about', step: 'sender', params: aboutParams }
    ];
    function snap(sec) { return sec.params().toString(); }
    function markSaved() { SECTIONS.forEach(function (s) { S.saved[s.row] = snap(s); }); }

    // Creates the campaign once the three describing steps are valid
    function createCampaign() {
        var p = new URLSearchParams();
        [fromParams(), contentParams(), varsParams(), trackParams(), aboutParams()].forEach(function (q) {
            q.forEach(function (v, k) { p.append(k, v); });
        });
        return post('/campaigns', p).then(function (d) {
            S.id = d.id;
            CFG.campaignId = d.id;
            if (d.name) S.about.name = d.name;
            var h = document.getElementById('w2-title');
            if (h && d.name) h.textContent = d.name;
            markSaved();
            root.setAttribute('data-mode', 'edit');
            return d;
        });
    }

    // Saves the sections of the steps that changed, one by one; resolves when done
    function saveChanged(only) {
        var todo = SECTIONS.filter(function (s) {
            return (!only || only.indexOf(s.step) !== -1) && S.saved[s.row] !== snap(s);
        });
        var chain = Promise.resolve();
        todo.forEach(function (s) {
            chain = chain.then(function () {
                var params = s.params();
                var key = snap(s);
                return post('/campaigns/' + encodeURIComponent(S.id) + '/section/' + s.row, params).then(function () {
                    S.saved[s.row] = key;
                    if (s.row === 'about' && S.about.name.trim()) {
                        var h = document.getElementById('w2-title');
                        if (h) h.textContent = S.about.name.trim();
                    }
                });
            });
        });
        return chain;
    }

    // Validates steps; returns the first invalid step id or ''
    function firstInvalid(ids) {
        for (var i = 0; i < ids.length; i++) if (firstKey(validate(ids[i]))) return ids[i];
        return '';
    }

    // Saves the campaign: creates it when new. Resolves to true when saved.
    function persist(steps) {
        var bad = firstInvalid(steps);
        if (bad) {
            if (bad !== S.step) go(bad, true);
            else { S.errors = validate(bad); renderStep(); }
            return Promise.resolve(false);
        }
        var op = isEdit() ? saveChanged(steps) : createCampaign().then(function () {
            history.replaceState(null, '', pageUrl(S.step));
            renderRuns();
        });
        return op.then(function () { return true; }).catch(function (err) {
            S.errors = {};
            setBanner(err.message, 'bad');
            return false;
        });
    }

    // ---------- navigation ----------

    var banner = el('div', 'w2-banner');
    banner.hidden = true;
    function setBanner(text, kind) {
        banner.textContent = text || '';
        banner.hidden = !text;
        banner.className = 'w2-banner is-' + (kind || 'bad');
        if (text) banner.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
    }

    function go(id, withErrors) {
        if (!canOpen(id)) return;
        if (stepIds().indexOf(id) === -1) id = 'audience';
        S.visited[S.step] = true;
        setBanner('');
        S.step = id;
        S.picker = -1;
        S.errors = withErrors ? validate(id) : {};
        sendError = '';
        renderAll();
        if (isEdit()) {
            try { history.replaceState(null, '', pageUrl(id)); } catch (e) { /* keep the URL */ }
        }
        var top = main.getBoundingClientRect().top + window.pageYOffset - 70;
        if (window.pageYOffset > top) window.scrollTo({ top: Math.max(top, 0), behavior: 'auto' });
    }

    // "Next": validate the step, save what it describes, open the following one
    function next() {
        var ids = stepIds();
        var i = ids.indexOf(S.step);
        var cur = S.step;
        var e = validate(cur);
        if (firstKey(e)) { S.errors = e; setBanner(''); renderStep(); focusError(); return; }
        S.visited[cur] = true;
        var after = function () { go(ids[Math.min(i + 1, ids.length - 1)]); };
        if (cur === 'settings') {
            // leaving the last describing step creates the campaign
            setBusy(true);
            persist(['sender', 'letter', 'settings']).then(function (ok) {
                setBusy(false);
                if (ok) after();
            });
            return;
        }
        if (SAVEABLE[cur] && isEdit()) {
            setBusy(true);
            persist([cur]).then(function (ok) { setBusy(false); if (ok) after(); });
            return;
        }
        after();
    }
    function prev() {
        var ids = stepIds();
        var i = ids.indexOf(S.step);
        if (i > 0) go(ids[i - 1]);
    }
    function saveOnly() {
        var steps = ['sender', 'letter', 'settings'];
        setBusy(true);
        persist(steps).then(function (ok) {
            setBusy(false);
            if (ok) { renderStep(); setBanner(t('w2.saved'), 'ok'); updateRail(); }
        });
    }

    function focusError() {
        var f = main.querySelector('[aria-invalid="true"], [data-err]:not([hidden])');
        if (f && f.scrollIntoView) f.scrollIntoView({ block: 'center', behavior: 'smooth' });
        var inp = main.querySelector('[aria-invalid="true"]');
        if (inp && inp.focus) inp.focus({ preventScroll: true });
    }

    function setBusy(v) {
        S.busy = v;
        Array.prototype.forEach.call(main.querySelectorAll('.w2-foot button'), function (b) { b.disabled = v; });
    }

    // ---------- send ----------

    function sendParams() {
        var p = new URLSearchParams();
        p.set('recipient_list_id', S.listId);
        var seg = segValue();
        if (seg) p.set('segment', JSON.stringify(seg));
        S.servers.forEach(function (s) { p.append('servers', s); });
        p.set('strategy', S.strategy);
        if (S.pilot.on && !JOB) { p.set('dry_run', 'on'); p.set('dry_run_limit', String(S.pilot.limit)); }
        if (S.when.mode === 'later' && S.when.at) {
            p.set('scheduled_at', S.when.at);
            p.set('tz', tzName);
            p.set('tz_offset', String(new Date(S.when.at).getTimezoneOffset()));
        }
        if (abActive()) {
            p.set('ab_test', 'on');
            p.set('ab_test_percent', String(S.ab.percent));
            p.set('ab_metric', S.ab.metric);
            p.set('ab_decide', S.ab.manual ? 'manual' : 'auto');
            if (!S.ab.manual) { p.set('ab_wait_days', String(S.ab.days)); p.set('ab_wait_hours', String(S.ab.hours)); }
        }
        return p;
    }

    function submit() {
        if (S.busy) return;
        var all = stepIds().filter(function (id) { return id !== 'check'; });
        var bad = firstInvalid(all);
        if (bad) { go(bad, true); return; }
        sendError = '';
        setBusy(true);
        persist(['sender', 'letter', 'settings']).then(function (ok) {
            if (!ok) { setBusy(false); return; }
            var url = JOB ? '/jobs/' + encodeURIComponent(JOB.id) + '/schedule' : '/campaigns/' + encodeURIComponent(S.id) + '/send';
            return post(url, sendParams()).then(function (d) {
                window.location.href = d.redirect || ('/campaigns/' + S.id);
            }, function (err) {
                sendError = err.message;
                setBusy(false);
                renderStep();
            });
        });
    }

    // ---------- step frame ----------

    function renderStep() {
        liveFns = [];
        main.textContent = '';
        var id = S.step;
        var meta = STEP_META[id];
        var card = el('div', 'w2-card');
        var head = el('header', 'w2-card-head');
        var n = stepIndex(id) + 1;
        head.appendChild(el('span', 'w2-card-n', t('w2.step_of', { n: n, total: stepIds().length })));
        var h = el('h2', 'w2-card-t', t(meta.name));
        h.tabIndex = -1;
        head.appendChild(h);
        head.appendChild(el('p', 'w2-lead', t(meta.lead)));
        card.appendChild(head);
        card.appendChild(banner);
        var body = el('div', 'w2-body');
        ({ sender: stepSender, letter: stepLetter, settings: stepSettings, audience: stepAudience, ab: stepAB, when: stepWhen, check: stepCheck })[id](body);
        card.appendChild(body);
        if (id === 'check' && sendError) {
            var se = callout('bad', t('w2.send_failed'), sendError);
            card.appendChild(se);
        }
        card.appendChild(footer());
        main.appendChild(card);
        fitThumbs(main);
    }

    function footer() {
        var f = el('footer', 'w2-foot');
        var ids = stepIds();
        var i = ids.indexOf(S.step);
        if (i > 0) f.appendChild(btn('btn', 'w2.back', prev));
        var right = el('div', 'w2-foot-r');
        if (SAVEABLE[S.step]) {
            right.appendChild(btn('btn', isEdit() ? 'w2.save' : 'w2.save_draft', saveOnly));
        }
        if (S.step === 'check') {
            var s = btn('btn btn-primary w2-send', sendLabelKey(), submit);
            sendBtnRef = s;
            right.appendChild(s);
        } else {
            right.appendChild(btn('btn btn-primary', 'w2.next', next));
        }
        f.appendChild(right);
        return f;
    }

    function renderRuns() {
        var box = document.getElementById('w2-runs');
        if (!box) return;
        box.textContent = '';
        if (!isEdit()) return;
        var jobs = CFG.jobs || [];
        var d = el('details', 'w2-runs');
        d.appendChild(el('summary', '', t('w2.runs') + (jobs.length ? ' (' + jobs.length + ')' : '')));
        var body = el('div', 'w2-runs-body');
        if (!jobs.length) body.appendChild(el('p', 'w2-help', t('cmp.no_runs')));
        jobs.forEach(function (j) {
            var a = el('a', 'w2-run');
            a.href = '/jobs/' + encodeURIComponent(j.id);
            var when = new Date(j.createdAt).toLocaleString(lang() === 'ru' ? 'ru-RU' : undefined, { dateStyle: 'medium', timeStyle: 'short' });
            add(a, el('span', 'w2-run-d', when), el('span', 'badge badge-' + j.status, j.status + (j.dryRun ? ' · ' + t('w2.pilot_short') : '')));
            body.appendChild(a);
        });
        var all = el('a', 'w2-link', t('cmp.all_runs'));
        all.href = '/campaigns/' + encodeURIComponent(S.id) + '/jobs';
        body.appendChild(all);
        d.appendChild(body);
        box.appendChild(d);
    }

    function renderAll() {
        renderRail();
        renderStep();
    }

    // ---------- start ----------

    function init() {
        SG = window.SendrySegment;
        if (!SG) { root.appendChild(el('p', 'alert alert-danger', 'segment.js is not loaded')); return; }
        var q = new URLSearchParams(window.location.search).get('step');
        if (isEdit()) {
            markSaved();
            ['sender', 'letter', 'settings'].forEach(function (id) { S.visited[id] = true; });
            if (S.listId) S.visited.audience = true;
        }
        var start = 'sender';
        if (!q && JOB) q = 'when';
        if (q && STEP_META[q] && stepIds().indexOf(q) !== -1 && canOpen(q)) start = q;
        else if (isEdit() && !q) start = 'sender';
        S.step = start;
        S.seg.on = S.seg.on && S.seg.conds.length > 0;
        if (S.listId || S.seg.on) segSync();
        renderRuns();
        renderAll();
        // the language switch rebuilds the texts built here
        Array.prototype.forEach.call(document.querySelectorAll('.lang-btn'), function (b) {
            b.addEventListener('click', function () { setTimeout(function () { renderRuns(); renderAll(); }, 0); });
        });
        window.addEventListener('resize', function () { fitThumbs(main); });
        window.addEventListener('beforeunload', function (e) {
            if (S.busy) return;
            var dirty = !isEdit() ? !!(S.from.email || S.versions[0].templateId) : SECTIONS.some(function (s) { return S.saved[s.row] !== snap(s); });
            if (!dirty) return;
            e.preventDefault();
            e.returnValue = '';
        });
    }

    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
    else init();
})();
