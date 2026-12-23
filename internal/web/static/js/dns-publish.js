// The "publish DNS records" dialog of a domain page: the value of every
// record can be edited, and the highlighted difference with the value in the
// zone follows the edits. Terms and shortening match dnssync/diff.go, which
// renders the first state.
(function () {
    var TERM_MAX = 48;

    function normalize(s) {
        return s.trim().replace(/^"/, '').replace(/"$/, '').split(/\s+/).filter(Boolean).join(' ');
    }

    function terms(kind, value) {
        value = normalize(value);
        if (kind === 'SPF') return value ? value.split(' ') : [];
        return value.split(';').map(function (t) { return t.trim(); }).filter(Boolean);
    }

    // Longest common subsequence of terms, removed terms in their old place
    function diff(a, b) {
        var lcs = [], i, j;
        for (i = 0; i <= a.length; i++) lcs.push(new Array(b.length + 1).fill(0));
        for (i = a.length - 1; i >= 0; i--) {
            for (j = b.length - 1; j >= 0; j--) {
                lcs[i][j] = a[i] === b[j] ? lcs[i + 1][j + 1] + 1 : Math.max(lcs[i + 1][j], lcs[i][j + 1]);
            }
        }
        var parts = [];
        i = j = 0;
        while (i < a.length || j < b.length) {
            if (i < a.length && j < b.length && a[i] === b[j]) {
                parts.push(['span', a[i]]);
                i++;
                j++;
            } else if (i < a.length && (j === b.length || lcs[i + 1][j] >= lcs[i][j + 1])) {
                parts.push(['del', a[i++]]);
            } else {
                parts.push(['ins', b[j++]]);
            }
        }
        return parts;
    }

    function renderDiff(box, kind, parts) {
        box.textContent = '';
        parts.forEach(function (p) {
            var el = document.createElement(p[0]);
            var text = kind === 'SPF' ? p[1] : p[1] + ';';
            if (text.length > TERM_MAX) {
                el.title = text;
                text = text.slice(0, 6) + '…' + text.slice(TERM_MAX, TERM_MAX + 20) + '…';
            }
            el.textContent = text;
            box.appendChild(el);
            box.appendChild(document.createTextNode(' '));
        });
    }

    var BADGES = {
        create: ['badge-warning', 'infra.dns_action_create'],
        merge: ['badge-warning', 'infra.dns_action_merge'],
        differs: ['badge-failed', 'infra.dns_action_differs'],
        noop: ['badge-success', 'infra.dns_action_noop']
    };

    function setBadge(rec, state) {
        var el = rec.querySelector('.dns-rec-head .badge');
        el.className = 'badge ' + BADGES[state][0];
        el.setAttribute('data-i18n', BADGES[state][1]);
        el.textContent = I18n.t(BADGES[state][1]);
    }

    function setupRecord(rec, onChange) {
        var kind = rec.getAttribute('data-dns-kind');
        var tick = rec.querySelector('input[name="record"]');
        var field = rec.querySelector('textarea');
        var current = rec.querySelector('[data-dns-current]').value;
        var reset = rec.querySelector('[data-dns-reset]');
        var forms = rec.querySelectorAll('[data-dns-form]');
        var suggested = field.value;

        function update() {
            var parts = diff(terms(kind, current), terms(kind, field.value));
            var has = function (op) { return parts.some(function (p) { return p[0] === op; }); };
            var changed = normalize(field.value) !== normalize(current);
            renderDiff(rec.querySelector('.dns-diff'), kind, parts);
            setBadge(rec, !changed ? 'noop' : !normalize(current) ? 'create' : kind === 'SPF' && !has('del') ? 'merge' : 'differs');
            // Nothing to write when the value is the one already in the zone
            tick.disabled = !changed;
            tick.checked = changed;
            reset.hidden = field.value === suggested;
            onChange();
        }

        field.addEventListener('input', update);
        reset.addEventListener('click', function () {
            field.value = suggested;
            update();
            field.focus();
        });
        forms.forEach(function (radio) {
            radio.addEventListener('change', function () {
                suggested = field.value = radio.getAttribute('data-value');
                rec.querySelectorAll('[data-dns-hint]').forEach(function (hint) {
                    hint.hidden = hint.getAttribute('data-dns-hint') !== radio.value;
                });
                update();
            });
        });
    }

    document.querySelectorAll('dialog.dns-dialog').forEach(function (dialog) {
        function count() {
            var n = dialog.querySelectorAll('input[name="record"]:checked').length;
            dialog.querySelector('[data-dns-count]').textContent = n;
            dialog.querySelector('button[type="submit"]').disabled = n === 0;
        }
        dialog.querySelectorAll('[data-dns-kind]').forEach(function (rec) { setupRecord(rec, count); });
        dialog.addEventListener('change', count);
        dialog.addEventListener('click', function (e) {
            if (e.target.closest('[data-dns-close]')) dialog.close();
        });
        // The backdrop belongs to the dialog element itself. Only a press that
        // starts there closes it:
        // selecting text in a field may end outside of it.
        dialog.addEventListener('mousedown', function (e) {
            if (e.target === dialog) dialog.close();
        });
        count();
    });

    document.querySelectorAll('[data-dns-open]').forEach(function (btn) {
        btn.addEventListener('click', function () {
            document.getElementById(btn.getAttribute('data-dns-open')).showModal();
        });
    });
})();
