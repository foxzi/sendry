// Sendry Web Application JavaScript

(function() {
    'use strict';

    // Filter forms apply as soon as a value changes; the submit button is only a no-JS fallback
    function initAutoFilters(root) {
        (root || document).querySelectorAll('form.filter-form[method="get" i]').forEach(function(form) {
            if (form.dataset.autoFilter) return;
            form.dataset.autoFilter = '1';
            var submit = function() {
                if (form.requestSubmit) form.requestSubmit(); else form.submit();
            };
            form.querySelectorAll('select').forEach(function(sel) {
                sel.addEventListener('change', submit);
            });
            form.querySelectorAll('input[type="text"], input[type="search"]').forEach(function(input) {
                var initial = input.value;
                input.addEventListener('change', function() {
                    if (input.value !== initial) submit();
                });
            });
            form.querySelectorAll('button[type="submit"], button:not([type])').forEach(function(btn) {
                btn.style.display = 'none';
            });
        });
    }

    // Partial reload: a [data-partial] region (filter form, pagination, results)
    // is refetched and swapped in place instead of reloading the whole page.
    // Links elsewhere on the page that point at it (href ending in #id) swap it too.
    // Without JS the forms and links still work as plain navigation to the anchor.
    function initPartials() {
        var regions = document.querySelectorAll('[data-partial][id]');
        if (!regions.length) return;
        var path = location.pathname;
        var pending = null;
        var pushed = false; // history entries exist only after the first swap

        function regionFor(el, url) {
            var inside = el.closest('[data-partial][id]');
            if (inside) return inside;
            var target = url.hash && document.getElementById(url.hash.slice(1));
            return target && target.hasAttribute('data-partial') ? target : null;
        }

        function load(region, url, opts) {
            if (pending) pending.abort();
            pending = new AbortController();
            region.classList.add('is-loading');
            fetch(url.pathname + url.search, { signal: pending.signal })
                .then(function(r) {
                    if (!r.ok) throw new Error('HTTP ' + r.status);
                    return r.text();
                })
                .then(function(html) {
                    var doc = new DOMParser().parseFromString(html, 'text/html');
                    var fresh = doc.getElementById(region.id);
                    if (!fresh) throw new Error('no #' + region.id + ' in response');
                    // keep keyboard focus on the same control (e.g. an auto-submitted filter)
                    var focused = document.activeElement;
                    var focusSel = null;
                    if (focused && region.contains(focused)) {
                        if (focused.id) focusSel = '#' + CSS.escape(focused.id);
                        else if (focused.name) focusSel = focused.tagName.toLowerCase() + '[name="' + CSS.escape(focused.name) + '"]';
                    }
                    region.replaceWith(fresh);
                    if (focusSel) {
                        var again = fresh.querySelector(focusSel);
                        if (again) again.focus({ preventScroll: true });
                    }
                    I18n.apply();
                    initAutoFilters(fresh);
                    if (opts.push) {
                        history.pushState({ partial: fresh.id }, '', url.pathname + url.search + '#' + fresh.id);
                        pushed = true;
                    }
                    if (opts.scroll) {
                        var top = fresh.getBoundingClientRect().top;
                        if (top < 0 || top > window.innerHeight / 2) fresh.scrollIntoView({ behavior: 'smooth' });
                    }
                })
                .catch(function(err) {
                    if (err.name === 'AbortError') return;
                    location.href = url.href; // fall back to a full page load
                });
        }

        document.addEventListener('submit', function(e) {
            var form = e.target;
            if (!(form.method || '').match(/^get$/i)) return;
            var url = new URL(form.action, location.href);
            if (url.pathname !== path) return;
            var region = regionFor(form, url);
            if (!region) return;
            e.preventDefault();
            url.search = new URLSearchParams(new FormData(form)).toString();
            load(region, url, { push: true });
        });

        document.addEventListener('click', function(e) {
            if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
            var a = e.target.closest('a[href]');
            // getAttribute: on SVG links (donut segments) href and target are not strings
            if (!a || a.getAttribute('target')) return;
            var url = new URL(a.getAttribute('href'), location.href);
            if (url.origin !== location.origin || url.pathname !== path) return;
            var region = regionFor(a, url);
            if (!region) return;
            e.preventDefault();
            load(region, url, { push: true, scroll: !a.closest('[data-partial]') || a.closest('.pagination') });
        });

        window.addEventListener('popstate', function() {
            if (!pushed) return;
            var region = document.querySelector('[data-partial][id]');
            if (region) load(region, new URL(location.href), {});
        });
    }

    // Desktop sidebar: collapse to icons, remembered per browser
    function initSidebarCollapse() {
        var btn = document.getElementById('sidebar-collapse');
        if (!btn) return;
        var root = document.documentElement;

        function apply(collapsed) {
            if (collapsed) root.setAttribute('data-nav', 'collapsed'); else root.removeAttribute('data-nav');
            btn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
            var key = collapsed ? 'nav.expand' : 'nav.collapse';
            btn.setAttribute('data-i18n-title', key);
            btn.title = I18n.t(key);
            btn.setAttribute('aria-label', btn.title);
            // Tooltips stand in for the hidden labels
            document.querySelectorAll('.sidebar .nav-item').forEach(function(item) {
                var label = item.querySelector('.nav-label');
                if (!label) return;
                if (collapsed) item.title = label.textContent.trim(); else item.removeAttribute('title');
            });
        }

        btn.addEventListener('click', function() {
            var collapsed = !root.hasAttribute('data-nav');
            localStorage.setItem('navCollapsed', collapsed ? '1' : '0');
            apply(collapsed);
        });
        document.querySelectorAll('.lang-btn').forEach(function(b) {
            b.addEventListener('click', function() { apply(root.hasAttribute('data-nav')); });
        });
        apply(root.hasAttribute('data-nav'));

        // Sections fold; the ones opened by hand are remembered per browser.
        // The current section stays open, it is not stored.
        document.querySelectorAll('.nav-sub-toggle').forEach(function(t) {
            t.addEventListener('click', function() {
                var sec = t.closest('.nav-section');
                var isOpen = sec.classList.toggle('open');
                t.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
                if (sec.classList.contains('current')) return;
                var name = sec.getAttribute('data-section'), list = [];
                try { list = JSON.parse(localStorage.getItem('navOpen') || '[]'); } catch (e) {}
                list = list.filter(function(n) { return n !== name; });
                if (isOpen) list.push(name);
                try { localStorage.setItem('navOpen', JSON.stringify(list)); } catch (e) {}
            });
        });

        // A long menu scrolls; bring the current page into view on load
        var nav = document.getElementById('sidebar-nav');
        var current = nav && nav.querySelector('.nav-sub-item.active');
        if (current) {
            var navBox = nav.getBoundingClientRect(), itemBox = current.getBoundingClientRect();
            if (itemBox.bottom > navBox.bottom || itemBox.top < navBox.top) {
                nav.scrollTop += itemBox.top - navBox.top - (navBox.height - itemBox.height) / 2;
            }
        }
    }

    // Theme Toggle
    function initThemeToggle() {
        var toggle = document.getElementById('theme-toggle');
        if (!toggle) return;

        var currentTheme = localStorage.getItem('theme') || 'light';
        updateThemeIcon(currentTheme);

        toggle.addEventListener('click', function() {
            var theme = document.documentElement.getAttribute('data-theme');
            var newTheme = theme === 'light' ? 'dark' : 'light';

            document.documentElement.setAttribute('data-theme', newTheme);
            localStorage.setItem('theme', newTheme);
            updateThemeIcon(newTheme);
        });
    }

    // Icons are shown/hidden by CSS based on [data-theme]
    function updateThemeIcon(theme) {
        var toggle = document.getElementById('theme-toggle');
        if (toggle) toggle.setAttribute('aria-pressed', theme === 'dark' ? 'true' : 'false');
    }

    // Mobile off-canvas navigation
    function initNavToggle() {
        var toggle = document.getElementById('nav-toggle');
        if (!toggle) return;
        var backdrop = document.getElementById('nav-backdrop');

        function setOpen(open) {
            document.body.classList.toggle('nav-open', open);
            toggle.setAttribute('aria-expanded', open ? 'true' : 'false');
        }

        toggle.addEventListener('click', function() {
            setOpen(!document.body.classList.contains('nav-open'));
        });
        if (backdrop) backdrop.addEventListener('click', function() { setOpen(false); });
        document.addEventListener('keydown', function(e) {
            if (e.key === 'Escape' && document.body.classList.contains('nav-open')) {
                setOpen(false);
                toggle.focus();
            }
        });
        window.addEventListener('resize', function() {
            if (window.innerWidth >= 900) setOpen(false);
        });
    }

    // Confirm dialogs
    function initConfirmDialogs() {
        document.addEventListener('click', function(e) {
            var target = e.target.closest('[data-confirm]');
            if (target) {
                var message = target.getAttribute('data-confirm') || I18n.t('confirm_delete');
                if (!confirm(message)) {
                    e.preventDefault();
                    e.stopPropagation();
                }
            }
        });
    }

    // Deleting a recipient list asks in a dialog instead of confirm(). A list
    // campaigns were sent to cannot be deleted: the dialog says so and links
    // those campaigns, instead of an error page after the confirm. The forms
    // are form[data-list-delete] (inside partial-reload regions, so the
    // listener is on the document); the server refuses such a delete anyway.
    function initListDeleteDialog() {
        var dialog, form;

        function build() {
            dialog = document.createElement('dialog');
            dialog.className = 'confirm-dialog';
            dialog.setAttribute('role', 'alertdialog');
            dialog.setAttribute('aria-labelledby', 'list-delete-title');
            dialog.setAttribute('aria-describedby', 'list-delete-text');
            // the padding is on the inner box: a click on the dialog element
            // itself is then only a click on the backdrop
            dialog.innerHTML =
                '<div class="confirm-dialog-box">' +
                '<h2 id="list-delete-title"></h2>' +
                '<p id="list-delete-text"></p>' +
                '<ul class="confirm-dialog-refs"></ul>' +
                '<p class="confirm-dialog-note"></p>' +
                '<div class="confirm-dialog-foot">' +
                    '<button type="button" class="btn btn-secondary" data-close></button>' +
                    '<button type="button" class="btn btn-danger" data-confirm-delete></button>' +
                '</div>' +
                '</div>';
            document.body.appendChild(dialog);
            dialog.addEventListener('click', function(e) {
                // a click on the backdrop lands on the dialog itself
                if (e.target === dialog || e.target.closest('[data-close]')) dialog.close();
                if (e.target.closest('[data-confirm-delete]') && form) {
                    dialog.close();
                    // a partial reload (Back after filtering) may have swapped
                    // the table: submit the same list's form that is there now
                    var f = form.isConnected ? form : document.querySelector(
                        'form[data-list-delete][action="' + CSS.escape(form.getAttribute('action')) + '"]');
                    if (f) f.submit(); // submit() does not fire the submit event again
                    else location.reload();
                }
            });
        }

        function open(f) {
            if (!dialog) build();
            form = f;
            var name = f.getAttribute('data-list-name') || '';
            var count = parseInt(f.getAttribute('data-list-count'), 10) || 0;
            var usedBy = f.querySelector('template[data-used-by]');
            var refs = dialog.querySelector('.confirm-dialog-refs');
            var note = dialog.querySelector('.confirm-dialog-note');
            var close = dialog.querySelector('[data-close]');
            var del = dialog.querySelector('[data-confirm-delete]');
            refs.replaceChildren();

            if (usedBy) {
                dialog.querySelector('h2').textContent = I18n.t('cmp.ld_blocked_title', {name: name});
                dialog.querySelector('#list-delete-text').textContent = I18n.t('cmp.ld_blocked_text');
                refs.appendChild(usedBy.content.cloneNode(true));
                note.textContent = I18n.t('cmp.ld_blocked_note');
                close.textContent = I18n.t('cmp.ld_ok');
                close.className = 'btn btn-primary'; // the only answer
                refs.hidden = note.hidden = false;
                del.hidden = true;
            } else {
                dialog.querySelector('h2').textContent = I18n.t('cmp.ld_title', {name: name});
                dialog.querySelector('#list-delete-text').textContent = count > 0
                    ? I18n.t('cmp.ld_text', {count: count.toLocaleString(document.documentElement.lang || undefined)})
                    : I18n.t('cmp.ld_text_empty');
                close.textContent = I18n.t('cancel');
                close.className = 'btn btn-secondary';
                del.textContent = I18n.t('cmp.delete_list');
                refs.hidden = note.hidden = true;
                del.hidden = false;
            }
            dialog.showModal();
            close.focus(); // the safe answer is the default one
        }

        document.addEventListener('submit', function(e) {
            var f = e.target.closest('form[data-list-delete]');
            if (!f) return;
            e.preventDefault();
            open(f);
        });
    }

    // Success flash messages auto-hide. Errors, warnings and blocks marked
    // alert-persistent (e.g. a new API key shown once) stay.
    function initFlashMessages() {
        var alerts = document.querySelectorAll('.alert-success:not(.alert-persistent)');
        alerts.forEach(function(alert) {
            setTimeout(function() {
                alert.style.opacity = '0';
                alert.style.transition = 'opacity 0.3s';
                setTimeout(function() {
                    alert.remove();
                }, 300);
            }, 5000);
        });
    }

    // The server renders times in the zone from the tz cookie. Without the cookie
    // (first page after an update) it sends UTC in <time class="local-time">,
    // converted here to the same format.
    function initLocalTimes() {
        function pad(n) { return (n < 10 ? '0' : '') + n; }
        document.querySelectorAll('time.local-time').forEach(function(el) {
            var d = new Date(el.getAttribute('datetime'));
            if (isNaN(d.getTime())) return;
            el.textContent = el.getAttribute('data-format')
                .replace('2006', d.getFullYear())
                .replace('01', pad(d.getMonth() + 1))
                .replace('02', pad(d.getDate()))
                .replace('15', pad(d.getHours()))
                .replace('04', pad(d.getMinutes()))
                .replace('05', pad(d.getSeconds()));
        });
    }

    // Hover/focus details for [data-tip] elements (domain list server state).
    // The tip is position: fixed so the scrolling table does not clip it;
    // it opens below the trigger, or above when there is no room.
    function initTips() {
        function place(el) {
            var tip = el.querySelector('.srv-status-tip');
            if (!tip) return;
            el.classList.add('is-open');
            var r = el.getBoundingClientRect();
            var h = tip.offsetHeight, w = tip.offsetWidth;
            var top = r.bottom + 6;
            if (top + h > window.innerHeight - 8) top = Math.max(8, r.top - h - 6);
            var left = Math.min(r.left, window.innerWidth - w - 8);
            tip.style.top = top + 'px';
            tip.style.left = Math.max(8, left) + 'px';
        }
        function close(el) { el.classList.remove('is-open'); }
        // Delegated: a partial reload replaces the tables with the tips in them.
        function tipOf(node) { return node && node.closest ? node.closest('[data-tip]') : null; }
        document.addEventListener('mouseover', function(e) {
            var el = tipOf(e.target);
            if (el && !el.contains(e.relatedTarget)) place(el);
        });
        document.addEventListener('mouseout', function(e) {
            var el = tipOf(e.target);
            if (el && !el.contains(e.relatedTarget) && document.activeElement !== el) close(el);
        });
        document.addEventListener('focusin', function(e) { var el = tipOf(e.target); if (el) place(el); });
        document.addEventListener('focusout', function(e) { var el = tipOf(e.target); if (el) close(el); });
        window.addEventListener('scroll', function() {
            document.querySelectorAll('[data-tip].is-open').forEach(close);
        }, true);
    }

    // tr.row-link[data-href]: a click anywhere in the row opens its page, with
    // Ctrl/Cmd or the middle button in a new tab. The row also holds a real
    // link for the keyboard. Controls and tips in the row keep their own click,
    // and selecting text does not navigate.
    function initRowLinks() {
        function open(e) {
            if (e.defaultPrevented || !e.target.closest) return;
            var row = e.target.closest('tr.row-link[data-href]');
            if (!row || e.target.closest('a, button, input, select, textarea, label, [data-tip]')) return;
            if (e.type === 'auxclick' && e.button !== 1) return;
            var sel = window.getSelection();
            if (sel && !sel.isCollapsed && sel.containsNode(row, true)) return;
            if (e.button === 1 || e.ctrlKey || e.metaKey || e.shiftKey) {
                window.open(row.dataset.href, '_blank', 'noopener');
            } else {
                window.location.href = row.dataset.href;
            }
        }
        document.addEventListener('click', open);
        document.addEventListener('auxclick', open);
    }

    // Name of an icon-only button (.btn-icon-sm) shown at once on hover or
    // keyboard focus, taken from its aria-label. One shared element with
    // position: fixed, so scrolling tables do not clip it. The native title
    // is taken off the button so the browser does not show a second tip.
    function initIconHints() {
        var hint = document.createElement('div');
        hint.className = 'icon-hint';
        hint.setAttribute('aria-hidden', 'true');
        document.body.appendChild(hint);
        var shownFor = null;

        function label(el) {
            if (el.title) {
                if (!el.getAttribute('aria-label')) el.setAttribute('aria-label', el.title);
                el.removeAttribute('title');
            }
            return el.getAttribute('aria-label');
        }
        function show(el) {
            var text = label(el);
            if (!text) return;
            shownFor = el;
            hint.textContent = text;
            hint.classList.add('is-open');
            var r = el.getBoundingClientRect();
            var top = r.top - hint.offsetHeight - 6;
            if (top < 8) top = r.bottom + 6;
            var left = r.left + r.width / 2 - hint.offsetWidth / 2;
            hint.style.top = top + 'px';
            hint.style.left = Math.max(8, Math.min(left, window.innerWidth - hint.offsetWidth - 8)) + 'px';
        }
        function hide() {
            shownFor = null;
            hint.classList.remove('is-open');
        }
        function target(e) {
            return e.target.closest ? e.target.closest('.btn-icon-sm') : null;
        }
        document.addEventListener('mouseover', function(e) {
            var el = target(e);
            if (el && el !== shownFor) show(el);
        });
        document.addEventListener('mouseout', function(e) {
            var el = target(e);
            if (el && !el.contains(e.relatedTarget)) hide();
        });
        document.addEventListener('focusin', function(e) {
            var el = target(e);
            if (el && el.matches(':focus-visible')) show(el);
        });
        document.addEventListener('focusout', hide);
        document.addEventListener('click', hide, true);
        document.addEventListener('keydown', function(e) { if (e.key === 'Escape') hide(); });
        window.addEventListener('scroll', hide, true);
    }

    // Initialize everything
    function init() {
        initIconHints();
        initLocalTimes();
        initThemeToggle();
        initNavToggle();
        initSidebarCollapse();
        initAutoFilters();
        initPartials();
        initConfirmDialogs();
        initListDeleteDialog();
        initFlashMessages();
        initTips();
        initRowLinks();
    }

    // Run on DOM ready
    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }
})();
