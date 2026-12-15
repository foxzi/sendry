(function() {
    'use strict';

    var data = window.__builderData;
    if (!data) return;

    var categories = data.categories || [];
    var wrapper = data.wrapper || '';

    var blockMap = {};
    categories.forEach(function(cat) {
        (cat.blocks || []).forEach(function(block) {
            blockMap[block.id] = block;
        });
    });

    var canvasBlocks = [];
    var uidCounter = 0;

    // The template keeps its own copy of every block (a section): edits here
    // never touch the block library, and library edits never reach the template.
    (data.initialSections || []).forEach(function(sec) {
        canvasBlocks.push({
            uid: ++uidCounter,
            sourceBlockId: sec.source_block_id || '',
            name: sec.name || '',
            html: sec.html || '',
            borderRadius: sec.border_radius || 0,
            paddingV: sec.padding_v || 0,
            paddingH: sec.padding_h || 0,
            background: sec.background || '',
            gapHeight: sec.gap_height || 0,
            gapColor: sec.gap_color || '',
            condition: sec.condition || ''
        });
    });
    if (canvasBlocks.length) {
        Promise.resolve().then(function() { renderCanvas(); });
    }

    var canvasContainer = document.getElementById('canvas-blocks');
    var canvasEmpty = document.getElementById('canvas-empty');
    var blockCount = document.getElementById('block-count');
    var htmlHidden = document.getElementById('html-hidden');
    var variablesHidden = document.getElementById('variables-hidden');

    var sectionsHidden = document.getElementById('sections-hidden');
    var form = document.getElementById('builder-form');

    var canvasBuild = document.getElementById('canvas-build');
    var canvasPreview = document.getElementById('canvas-preview');
    var canvasCode = document.getElementById('canvas-code');
    var canvasLinks = document.getElementById('canvas-links');
    var previewFrame = document.getElementById('preview-frame');
    var codeOutput = document.getElementById('code-output');

    document.querySelectorAll('.canvas-tab').forEach(function(tab) {
        tab.addEventListener('click', function() {
            document.querySelectorAll('.canvas-tab').forEach(function(t) { t.classList.remove('active'); });
            this.classList.add('active');

            var target = this.getAttribute('data-tab');
            canvasBuild.style.display = target === 'build' ? '' : 'none';
            canvasPreview.style.display = target === 'preview' ? '' : 'none';
            canvasCode.style.display = target === 'code' ? '' : 'none';
            if (canvasLinks) canvasLinks.style.display = target === 'links' ? '' : 'none';

            if (target === 'preview') {
                var dataTa = document.getElementById('builder-preview-data');
                if (dataTa && !dataTa.value.trim()) {
                    try { dataTa.value = JSON.stringify(buildSkeleton(assembleHTML()), null, 2); } catch (e) {}
                }
                updatePreview();
            }
            if (target === 'code') updateCode();
            if (target === 'links') renderLinks();
        });
    });

    document.querySelectorAll('.block-card').forEach(function(card) {
        card.addEventListener('click', function() {
            var blockId = this.getAttribute('data-block-id');
            var block = blockMap[blockId];
            if (!block) return;
            addBlock(block);
        });
    });

    function addBlock(block) {
        var uid = ++uidCounter;
        canvasBlocks.push({
            uid: uid,
            sourceBlockId: block.id,
            name: block.name,
            html: block.html,
            borderRadius: block.border_radius || 0,
            paddingV: block.padding_v || 0,
            paddingH: block.padding_h || 0,
            background: block.background || '',
            gapHeight: 0,
            gapColor: '',
            condition: ''
        });
        renderCanvas();
    }

    function removeBlock(uid) {
        canvasBlocks = canvasBlocks.filter(function(b) { return b.uid !== uid; });
        renderCanvas();
    }

    function moveBlock(uid, direction) {
        var idx = -1;
        for (var i = 0; i < canvasBlocks.length; i++) {
            if (canvasBlocks[i].uid === uid) { idx = i; break; }
        }
        if (idx === -1) return;
        var newIdx = idx + direction;
        if (newIdx < 0 || newIdx >= canvasBlocks.length) return;
        var tmp = canvasBlocks[idx];
        canvasBlocks[idx] = canvasBlocks[newIdx];
        canvasBlocks[newIdx] = tmp;
        renderCanvas();
    }

    function duplicateBlock(uid) {
        var idx = -1;
        for (var i = 0; i < canvasBlocks.length; i++) {
            if (canvasBlocks[i].uid === uid) { idx = i; break; }
        }
        if (idx === -1) return;
        var orig = canvasBlocks[idx];
        var newUid = ++uidCounter;
        canvasBlocks.splice(idx + 1, 0, {
            uid: newUid,
            sourceBlockId: orig.sourceBlockId,
            name: orig.name,
            html: orig.html,
            borderRadius: orig.borderRadius || 0,
            paddingV: orig.paddingV || 0,
            paddingH: orig.paddingH || 0,
            background: orig.background || '',
            gapHeight: orig.gapHeight || 0,
            gapColor: orig.gapColor || '',
            condition: orig.condition || ''
        });
        // A copy is usually made to fill in other content: open its panel
        openPanels[newUid] = true;
        renderCanvas();
        var copyEl = canvasContainer.querySelector('.builder-block[data-uid="' + newUid + '"]');
        if (copyEl) copyEl.scrollIntoView({block: 'start', behavior: 'smooth'});
    }

    // Translation helper: builder.js may run before i18n.js is loaded, so fall back to English.
    function tr(key, fallback, params) {
        if (window.I18n) return I18n.t(key, params);
        var text = fallback;
        if (params) { for (var p in params) text = text.replace('{' + p + '}', params[p]); }
        return text;
    }
    function blockCountText(n) {
        var lang = (window.I18n && I18n.getLang) ? I18n.getLang() : 'en';
        var form;
        if (lang === 'ru') {
            var m10 = n % 10, m100 = n % 100;
            form = (m10 === 1 && m100 !== 11) ? 'one' : ((m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14)) ? 'few' : 'many');
        } else {
            form = n === 1 ? 'one' : 'many';
        }
        var fb = n + ' block' + (n !== 1 ? 's' : '');
        return tr('tpl.b_blocks_' + form, fb, {n: n});
    }

    function renderCanvas() {
        closeInspector();
        canvasContainer.innerHTML = '';

        if (canvasBlocks.length === 0) {
            canvasEmpty.style.display = '';
            blockCount.textContent = blockCountText(0);
            return;
        }

        canvasEmpty.style.display = 'none';
        blockCount.textContent = blockCountText(canvasBlocks.length);

        canvasBlocks.forEach(function(item) {
            var el = document.createElement('div');
            el.className = 'builder-block';
            el.setAttribute('data-uid', item.uid);
            el.draggable = true;

            var label = document.createElement('div');
            label.className = 'builder-block-label';
            label.textContent = item.name;
            el.appendChild(label);

            var controls = document.createElement('div');
            controls.className = 'builder-block-controls';

            var btnUp = document.createElement('button');
            btnUp.type = 'button';
            btnUp.textContent = '\u2191';
            btnUp.title = tr('tpl.b_move_up', 'Move up');
            btnUp.addEventListener('click', function(e) { e.stopPropagation(); moveBlock(item.uid, -1); });

            var btnDown = document.createElement('button');
            btnDown.type = 'button';
            btnDown.textContent = '\u2193';
            btnDown.title = tr('tpl.b_move_down', 'Move down');
            btnDown.addEventListener('click', function(e) { e.stopPropagation(); moveBlock(item.uid, 1); });

            var btnDup = document.createElement('button');
            btnDup.type = 'button';
            btnDup.textContent = '\u2750';
            btnDup.title = tr('tpl.b_duplicate', 'Duplicate');
            btnDup.addEventListener('click', function(e) { e.stopPropagation(); duplicateBlock(item.uid); });

            var btnDel = document.createElement('button');
            btnDel.type = 'button';
            btnDel.textContent = '\u2715';
            btnDel.title = tr('tpl.b_remove', 'Remove');
            btnDel.style.color = 'var(--error)';
            btnDel.addEventListener('click', function(e) { e.stopPropagation(); removeBlock(item.uid); });

            var btnCode = document.createElement('button');
            btnCode.type = 'button';
            btnCode.textContent = '</>';
            btnCode.title = tr('tpl.b_edit_html', 'Edit HTML of this block');
            btnCode.addEventListener('click', function(e) { e.stopPropagation(); toggleCodeEditor(item, el); });

            var btnEdit = document.createElement('button');
            btnEdit.type = 'button';
            btnEdit.className = 'builder-edit-btn' + (openPanels[item.uid] ? ' active' : '');
            btnEdit.textContent = '\u270e ' + tr('tpl.b_edit_short', 'Content');
            btnEdit.title = tr('tpl.b_edit_content', 'Edit images, links and texts');
            btnEdit.setAttribute('aria-expanded', String(!!openPanels[item.uid]));
            btnEdit.addEventListener('click', function(e) { e.stopPropagation(); togglePanel(item, el); });

            controls.appendChild(btnEdit);
            controls.appendChild(btnCode);
            controls.appendChild(btnUp);
            controls.appendChild(btnDown);
            controls.appendChild(btnDup);
            controls.appendChild(btnDel);
            el.appendChild(controls);

            el.appendChild(buildPreview(item));
            if (openPanels[item.uid]) el.appendChild(buildPanel(item, el));
            if (openCodeEditors[item.uid]) el.appendChild(buildCodeEditor(item, el));

            var isLast = (canvasBlocks.indexOf(item) === canvasBlocks.length - 1);
            var spacerVisual = null;
            if (!isLast) {
                var gap = document.createElement('div');
                gap.className = 'builder-block-gap';
                gap.style.cssText = 'display:flex; align-items:center; gap:0.5rem; padding:0.5rem 0.75rem; border-top:1px dashed var(--border); font-size:0.8rem; color:var(--text-muted);';
                gap.innerHTML =
                    '<span>' + tr('tpl.b_gap_below', 'Gap below:') + '</span>' +
                    '<input type="number" min="0" max="200" step="2" value="' + (parseInt(item.gapHeight, 10) || 0) + '" style="width:70px; padding:0.2rem 0.4rem;"> px' +
                    '<span style="margin-left:0.5rem;">' + tr('tpl.b_color', 'Color:') + '</span>' +
                    '<input type="color" value="' + (/^#[0-9a-f]{6}$/i.test(item.gapColor || '') ? item.gapColor : '#ffffff') + '" style="width:30px; height:24px; padding:0;">' +
                    '<label style="display:flex; align-items:center; gap:0.25rem;"><input type="checkbox"' + (item.gapColor ? ' checked' : '') + '> ' + tr('tpl.b_filled', 'filled') + '</label>';

                var heightInput = gap.querySelector('input[type="number"]');
                var colorInput = gap.querySelector('input[type="color"]');
                var fillCheckbox = gap.querySelector('input[type="checkbox"]');

                spacerVisual = document.createElement('div');
                spacerVisual.className = 'builder-block-spacer-visual';
                function refreshVisual() {
                    spacerVisual.style.height = (item.gapHeight || 0) + 'px';
                    spacerVisual.style.background = item.gapColor || 'transparent';
                }
                refreshVisual();

                heightInput.addEventListener('input', function() {
                    item.gapHeight = parseInt(this.value, 10) || 0;
                    refreshVisual();
                    syncViews();
                });

                colorInput.addEventListener('input', function() {
                    if (!fillCheckbox.checked) fillCheckbox.checked = true;
                    item.gapColor = this.value;
                    refreshVisual();
                    syncViews();
                });
                fillCheckbox.addEventListener('change', function() {
                    item.gapColor = this.checked ? (colorInput.value || '#75B72B') : '';
                    refreshVisual();
                    syncViews();
                });

                el.appendChild(gap);
            }

            var condBar = document.createElement('div');
            condBar.style.cssText = 'display:flex; align-items:center; gap:0.5rem; padding:0.4rem 0.75rem; border-top:1px dashed var(--border); font-size:0.8rem; color:var(--text-muted); background:rgba(255,255,255,0.5);';
            var condInputId = 'block-cond-' + item.uid;
            condBar.innerHTML =
                '<label for="' + condInputId + '">' + tr('tpl.b_show_if', 'Show if:') + '</label>' +
                '<input id="' + condInputId + '" type="text" value="' + (item.condition || '').replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;') + '"' +
                ' placeholder="' + tr('tpl.b_show_if_ph', 'VariableName (empty = always)') + '" style="flex:1; padding:0.2rem 0.4rem; font-family:monospace;">' +
                '<span class="text-muted" style="font-size:0.75rem;">' + tr('tpl.b_show_if_hint', 'renders if {{.X}} is truthy') + '</span>';
            var condInput = condBar.querySelector('input');
            condInput.addEventListener('input', function() {
                item.condition = this.value.trim();
                syncViews();
            });
            el.appendChild(condBar);

            el.addEventListener('dragstart', function(e) {
                e.dataTransfer.setData('text/plain', String(item.uid));
                el.classList.add('dragging');
            });
            el.addEventListener('dragend', function() {
                el.classList.remove('dragging');
                clearDropIndicators();
            });
            el.addEventListener('dragover', function(e) {
                e.preventDefault();
                var rect = el.getBoundingClientRect();
                var midY = rect.top + rect.height / 2;
                clearDropIndicators();
                if (e.clientY < midY) {
                    el.style.borderTopColor = 'var(--primary)';
                    el.style.borderTopWidth = '3px';
                } else {
                    el.style.borderBottomColor = 'var(--primary)';
                    el.style.borderBottomWidth = '3px';
                }
            });
            el.addEventListener('dragleave', function() {
                el.style.borderTopColor = '';
                el.style.borderTopWidth = '';
                el.style.borderBottomColor = '';
                el.style.borderBottomWidth = '';
            });
            el.addEventListener('drop', function(e) {
                e.preventDefault();
                clearDropIndicators();
                var draggedUid = parseInt(e.dataTransfer.getData('text/plain'), 10);
                if (isNaN(draggedUid) || draggedUid === item.uid) return;

                var rect = el.getBoundingClientRect();
                var midY = rect.top + rect.height / 2;
                var insertBefore = e.clientY < midY;

                var draggedItem = null;
                canvasBlocks = canvasBlocks.filter(function(b) {
                    if (b.uid === draggedUid) { draggedItem = b; return false; }
                    return true;
                });
                if (!draggedItem) return;

                var targetIdx = -1;
                for (var i = 0; i < canvasBlocks.length; i++) {
                    if (canvasBlocks[i].uid === item.uid) { targetIdx = i; break; }
                }
                if (targetIdx === -1) {
                    canvasBlocks.push(draggedItem);
                } else {
                    canvasBlocks.splice(insertBefore ? targetIdx : targetIdx + 1, 0, draggedItem);
                }
                renderCanvas();
            });

            canvasContainer.appendChild(el);
            if (spacerVisual) {
                canvasContainer.appendChild(spacerVisual);
            }
        });
    }

    function buildPreview(item) {
        var preview = document.createElement('div');
        preview.className = 'builder-block-preview';
        var previewHtml = '<table role="presentation" width="600" cellpadding="0" cellspacing="0" border="0" style="background:#ffffff; margin:0 auto;">' +
            previewHTML(item.html) + '</table>';
        preview.appendChild(safeFragment(previewHtml));
        enableInlineEdit(preview, item);
        enableCanvasClicks(preview, item);
        return preview;
    }

    // Re-renders the preview of one section in place, keeping the rest of the
    // canvas (and the focus of its code editor) untouched.
    function refreshPreview(item, el) {
        var old = el.querySelector('.builder-block-preview');
        if (old) old.replaceWith(buildPreview(item));
        reanchorInspector(item);
    }

    // Tabs other than Build show the assembled template: keep them current.
    function syncViews() {
        if (canvasPreview && canvasPreview.style.display !== 'none') updatePreview();
        if (canvasCode && canvasCode.style.display !== 'none') updateCode();
        if (canvasLinks && canvasLinks.style.display !== 'none') renderLinks();
    }

    // ---- Section HTML editor ----
    var openCodeEditors = {};

    function toggleCodeEditor(item, el) {
        var existing = el.querySelector('.builder-block-code');
        if (existing) {
            existing.remove();
            delete openCodeEditors[item.uid];
            return;
        }
        openCodeEditors[item.uid] = true;
        var editor = buildCodeEditor(item, el);
        el.appendChild(editor);
        editor.querySelector('textarea').focus();
    }

    function buildCodeEditor(item, el) {
        var box = document.createElement('div');
        box.className = 'builder-block-code';
        var ta = document.createElement('textarea');
        ta.className = 'input code';
        ta.spellcheck = false;
        ta.value = item.html;
        ta.rows = Math.min(30, Math.max(8, item.html.split('\n').length + 1));
        var timer = null;
        ta.addEventListener('input', function() {
            // The source is updated at once so a save right after typing
            // keeps it; only the redraw waits.
            if (!ta.value.trim()) return; // an empty section would be dropped on save
            item.html = ta.value;
            clearTimeout(timer);
            timer = setTimeout(function() {
                refreshPreview(item, el);
                refreshPanel(item, el);
                syncViews();
            }, 400);
        });
        ta.addEventListener('mousedown', function(e) { e.stopPropagation(); });
        ta.addEventListener('focus', function() { el.draggable = false; });
        ta.addEventListener('blur', function() { el.draggable = true; });
        var hint = document.createElement('small');
        hint.className = 'form-help';
        hint.textContent = tr('tpl.b_edit_html_hint', 'Changes apply only to this email; the block in the library stays as it is.');
        box.appendChild(ta);
        box.appendChild(hint);
        return box;
    }

    // ---- Links ----
    // linkTags finds the tags with an href in a section's source HTML, in
    // document order, with the position of the href value. Besides <a> this
    // catches VML buttons for Outlook (<v:roundrect href>), usually inside
    // <!--[if mso]> comments: they must follow the address of their <a>.
    var LINK_TAG_RE = /<([a-zA-Z][\w:-]*)\b[^>]*>/g;
    var HREF_RE = /(\shref\s*=\s*)(?:"([^"]*)"|'([^']*)')/i;

    function decodeAttr(v) {
        var t = document.createElement('textarea');
        t.innerHTML = v;
        return t.value;
    }

    function commentRanges(html) {
        var out = [], re = /<!--[\s\S]*?-->/g, m;
        while ((m = re.exec(html)) !== null) out.push([m.index, m.index + m[0].length]);
        return out;
    }

    function linkTags(html) {
        var out = [];
        var comments = commentRanges(html);
        var lower = html.toLowerCase();
        var m;
        LINK_TAG_RE.lastIndex = 0;
        while ((m = LINK_TAG_RE.exec(html)) !== null) {
            var tag = m[0];
            var name = m[1].toLowerCase();
            var isA = name === 'a';
            var hm = HREF_RE.exec(tag);
            if (!isA && (!hm || name === 'link' || name === 'base')) continue;
            var at = m.index;
            var link = {start: at, tag: tag, isA: isA, href: null, text: '',
                inComment: comments.some(function(c) { return at > c[0] && at < c[1]; })};
            if (hm) {
                var raw = hm[2] !== undefined ? hm[2] : hm[3];
                link.href = decodeAttr(raw);
                link.quote = hm[2] !== undefined ? '"' : "'";
                link.valueStart = m.index + hm.index + hm[1].length + 1;
                link.valueEnd = link.valueStart + raw.length;
            }
            var close = isA ? lower.indexOf('</a', m.index + tag.length) : -1;
            var inner = close === -1 ? '' : html.slice(m.index + tag.length, close);
            var text = inner.replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ').trim();
            if (!text) {
                var alt = /<img\b[^>]*\salt\s*=\s*["']([^"']*)["']/i.exec(inner);
                text = /<img\b/i.test(inner) ? '[' + tr('tpl.b_link_image', 'image') + (alt && alt[1] ? ': ' + alt[1] : '') + ']' : '';
            }
            link.text = isA ? decodeAttr(text) : 'Outlook';
            out.push(link);
        }
        return out;
    }

    // The quote and angle brackets are escaped (tags are found by <[^>]*>,
    // so a raw > would cut the tag); a bare & stays as typed, as in
    // hand-written email HTML (link tracking reads the href as is).
    function encodeAttr(v, quote) {
        v = v.replace(/</g, '&lt;').replace(/>/g, '&gt;');
        return quote === '"' ? v.replace(/"/g, '&quot;') : v.replace(/'/g, '&#39;');
    }

    // setHrefs rewrites the href of the links of html selected by pick(link, n).
    function setHrefs(html, value, pick) {
        var links = linkTags(html);
        for (var i = links.length - 1; i >= 0; i--) {
            var l = links[i];
            if (l.href === null || !pick(l, i)) continue;
            html = html.slice(0, l.valueStart) + encodeAttr(value, l.quote) + html.slice(l.valueEnd);
        }
        return html;
    }

    // outlookCopies returns the start positions of the Outlook-only (VML)
    // links that duplicate the visible link: those with the same address
    // between it and the neighbouring visible link. Which neighbour is a
    // property of the whole section: copies usually come right before their
    // <a> (<!--[if mso]>…<![endif]--><a …>), but if the section has copies
    // after its last visible link and none before its first, they come after.
    // Looking the other way is only a fallback for a button without a copy
    // on the usual side.
    function outlookCopies(html, link) {
        var all = linkTags(html), i = -1, out = [], j;
        for (j = 0; j < all.length; j++) if (all[j].start === link.start) { i = j; break; }
        if (i < 0) return out;
        function hidden(l) { return !l.isA || l.inComment; }
        var first = -1, last = -1;
        for (j = 0; j < all.length; j++) if (!hidden(all[j])) { if (first < 0) first = j; last = j; }
        var hiddenBefore = first > 0, hiddenAfter = last >= 0 && last < all.length - 1;
        var dir = hiddenAfter && !hiddenBefore ? 1 : -1;
        function collect(d, onlyAtEdge) {
            var found = [], k;
            for (k = i + d; k >= 0 && k < all.length && hidden(all[k]); k += d) {
                if (all[k].href === link.href) found.push(all[k].start);
            }
            // Copies that end at another visible link belong to that link
            if (onlyAtEdge && k >= 0 && k < all.length) return;
            out.push.apply(out, found);
        }
        collect(dir, false);
        if (!out.length) collect(-dir, true);
        return out;
    }

    function visibleLinks(html) {
        return linkTags(html).filter(function(l) { return l.isA && !l.inComment; });
    }

    // ---- Content panel ----
    // The panel lists the images, links and texts of a section as form
    // fields. Edits go straight into the section source by position, so the
    // markup around them stays byte for byte as it was. Fields are addressed
    // by their number within their kind; positions are looked up again on
    // every edit since other edits shift them.
    var openPanels = {};

    var ATTR_RE_CACHE = {};
    function attrPos(tag, name) {
        var re = ATTR_RE_CACHE[name] || (ATTR_RE_CACHE[name] =
            new RegExp('(\\s' + name + '\\s*=\\s*)(?:"([^"]*)"|\'([^\']*)\'|([^\\s"\'>]+))', 'i'));
        var m = re.exec(tag);
        if (!m) return null;
        var quoted = m[2] !== undefined || m[3] !== undefined;
        var raw = m[2] !== undefined ? m[2] : (m[3] !== undefined ? m[3] : m[4]);
        var start = m.index + m[1].length + (quoted ? 1 : 0);
        return {start: start, end: start + raw.length, value: decodeAttr(raw),
            quote: m[3] !== undefined ? "'" : '"', quoted: quoted};
    }

    function skipRanges(html) {
        var out = [], re = /<!--[\s\S]*?-->|<style\b[\s\S]*?<\/style>|<script\b[\s\S]*?<\/script>/gi, m;
        while ((m = re.exec(html)) !== null) out.push([m.index, m.index + m[0].length]);
        return out;
    }
    function inRanges(pos, ranges) {
        return ranges.some(function(r) { return pos >= r[0] && pos < r[1]; });
    }

    // Text that is only template actions or spaces is not content
    var NOT_TEXT_RE = /^(?:\s|&nbsp;|\u00a0|\{\{[\s\S]*?\}\})*$/;

    function sectionFields(html) {
        var skip = skipRanges(html);
        var images = [], texts = [], slots = [];
        var tagRE = /<[^>]*>/g, m, last = 0;
        // Every gap between tags is a slot, whether it holds text or not.
        // Slot numbers only depend on the tags, which text edits never add or
        // remove, so a text field stays bound to its slot even when its value
        // stops counting as text (emptied, or replaced by a {{variable}}).
        function addText(from, to) {
            var raw = html.slice(from, to);
            var lead = raw.length - raw.replace(/^\s+/, '').length;
            var trimmed = raw.trim();
            var t = {start: from + lead, end: from + lead + trimmed.length, value: decodeAttr(trimmed), slot: slots.length};
            slots.push(t);
            if (!NOT_TEXT_RE.test(raw)) texts.push(t);
        }
        while ((m = tagRE.exec(html)) !== null) {
            if (!inRanges(m.index, skip) && !inRanges(last, skip)) addText(last, m.index);
            last = m.index + m[0].length;
            if (inRanges(m.index, skip) || !/^<img\b/i.test(m[0])) continue;
            var src = attrPos(m[0], 'src');
            var alt = attrPos(m[0], 'alt');
            images.push({
                tagStart: m.index,
                tagEnd: last,
                src: src && {start: m.index + src.start, end: m.index + src.end, value: src.value, quote: src.quote, quoted: src.quoted},
                alt: alt && {start: m.index + alt.start, end: m.index + alt.end, value: alt.value, quote: alt.quote, quoted: alt.quoted}
            });
        }
        if (!inRanges(last, skip)) addText(last, html.length);
        return {images: images, links: visibleLinks(html), texts: texts, slots: slots};
    }

    function encodeText(v) {
        return v.replace(/&(?=[a-zA-Z#][a-zA-Z0-9]*;)/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
    }
    function writeAttr(html, pos, value) {
        var v = encodeAttr(value, pos.quote);
        if (!pos.quoted) v = pos.quote + v + pos.quote;
        return html.slice(0, pos.start) + v + html.slice(pos.end);
    }
    // insertAttr adds name="value" to the tag ending at tagEnd
    function insertAttr(html, tagEnd, name, value) {
        var at = html.charAt(tagEnd - 2) === '/' ? tagEnd - 2 : tagEnd - 1;
        return html.slice(0, at) + ' ' + name + '="' + encodeAttr(value, '"') + '"' + html.slice(at);
    }

    function setImageAttr(html, n, name, value) {
        var img = sectionFields(html).images[n];
        if (!img) return html;
        if (img[name]) return writeAttr(html, img[name], value);
        return insertAttr(html, img.tagEnd, name, value);
    }
    // setText replaces the text in slot n (see sectionFields)
    function setText(html, n, value) {
        var t = sectionFields(html).slots[n];
        if (!t) return html;
        return html.slice(0, t.start) + encodeText(value) + html.slice(t.end);
    }

    // ---- Shared field helpers ----
    function makeField(parent, labelText, value, onInput, opts) {
        opts = opts || {};
        var wrap = document.createElement('label');
        wrap.className = 'builder-field';
        var l = document.createElement('span');
        l.className = 'builder-field-label';
        l.textContent = labelText;
        var input = document.createElement(opts.multiline ? 'textarea' : 'input');
        if (!opts.multiline) input.type = 'text';
        else input.rows = Math.min(4, Math.max(1, Math.ceil(value.length / 70)));
        input.className = 'input';
        if (opts.mono) input.classList.add('builder-mono');
        if (opts.placeholder) input.placeholder = opts.placeholder;
        input.value = value;
        input.spellcheck = !opts.mono;
        input.addEventListener('input', function() { onInput(input.value, false); });
        input.addEventListener('change', function() { onInput(input.value, true); });
        if (labelText) wrap.appendChild(l);
        wrap.appendChild(input);
        parent.appendChild(wrap);
        return input;
    }

    function isPreviewableSrc(src) {
        return /^(https?:)?\/\//i.test(src) || /^\/uploads\//.test(src);
    }

    // imageSourceButtons: "Upload…" and "From media library" for one image.
    // useSrc(url) receives the chosen address.
    function imageSourceButtons(useSrc) {
        var box = document.createElement('div');
        var actions = document.createElement('div');
        actions.className = 'builder-img-actions';
        var file = document.createElement('input');
        file.type = 'file';
        file.accept = 'image/png,image/jpeg,image/gif,image/webp,image/svg+xml';
        file.hidden = true;
        var upload = document.createElement('button');
        upload.type = 'button';
        upload.className = 'btn btn-sm btn-secondary';
        upload.textContent = tr('tpl.b_panel_upload', 'Upload…');
        upload.addEventListener('click', function() { file.click(); });
        var pick = document.createElement('button');
        pick.type = 'button';
        pick.className = 'btn btn-sm btn-secondary';
        pick.textContent = tr('tpl.b_panel_media', 'From media library');
        pick.setAttribute('aria-expanded', 'false');
        var status = document.createElement('span');
        status.className = 'builder-img-status';
        status.setAttribute('role', 'status');
        var gallery = document.createElement('div');
        gallery.className = 'builder-gallery';
        gallery.hidden = true;

        file.addEventListener('change', function() {
            if (!file.files.length) return;
            var fd = new FormData();
            fd.append('file', file.files[0]);
            status.textContent = tr('tpl.b_panel_uploading', 'Uploading…');
            fetch('/media/upload', {method: 'POST', body: fd, credentials: 'same-origin', headers: {'Accept': 'application/json'}})
                .then(function(r) {
                    if (!r.ok) return r.text().then(function(t) { throw new Error(t.replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ').trim().slice(0, 200)); });
                    return r.json();
                })
                .then(function(m) { status.textContent = ''; useSrc(m.url); })
                .catch(function(err) { status.textContent = tr('tpl.b_panel_upload_failed', 'Upload failed: ') + err.message; })
                .then(function() { file.value = ''; });
        });
        pick.addEventListener('click', function() {
            var open = gallery.hidden;
            gallery.hidden = !open;
            pick.setAttribute('aria-expanded', String(open));
            if (!open) return;
            gallery.textContent = tr('tpl.b_panel_loading', 'Loading…');
            fetch('/media/api', {credentials: 'same-origin'})
                .then(function(r) { return r.json(); })
                .then(function(files) {
                    gallery.replaceChildren();
                    files = (files || []).filter(function(mf) { return /^image\//.test(mf.mime_type || ''); });
                    if (!files.length) { gallery.textContent = tr('tpl.b_panel_media_empty', 'No images in the media library yet. Upload one with "Upload…".'); return; }
                    files.forEach(function(mf) {
                        var b = document.createElement('button');
                        b.type = 'button';
                        b.title = mf.orig_name || mf.name;
                        var im = document.createElement('img');
                        im.src = mf.url;
                        im.alt = mf.orig_name || '';
                        im.loading = 'lazy';
                        b.appendChild(im);
                        b.addEventListener('click', function() {
                            gallery.hidden = true;
                            pick.setAttribute('aria-expanded', 'false');
                            useSrc(mf.url);
                        });
                        gallery.appendChild(b);
                    });
                })
                .catch(function(err) { gallery.textContent = err.message; });
        });
        actions.appendChild(upload);
        actions.appendChild(pick);
        actions.appendChild(status);
        actions.appendChild(file);
        box.appendChild(actions);
        box.appendChild(gallery);
        return box;
    }

    // ---- Element inspector ----
    // A click on a link or an image of the canvas selects it and opens a small
    // inspector right under it. The inspector never takes the focus, so the
    // text of a link stays editable in place; it closes on Escape, on a click
    // elsewhere, or with its close button. Elements are addressed by their
    // number among the visible <a> / <img> of the section (the preview keeps
    // the same order as the source).
    var inspector = null; // {box, item, el, imgN, linkN}

    function closeInspector() {
        if (!inspector) return;
        inspector.box.remove();
        document.querySelectorAll('.builder-selected').forEach(function(n) { n.classList.remove('builder-selected'); });
        inspector = null;
    }
    document.addEventListener('pointerdown', function(e) {
        if (!inspector) return;
        if (inspector.box.contains(e.target)) return;
        var sel = e.target.closest && e.target.closest('.builder-block-preview a, .builder-block-preview img');
        if (sel) return; // the click handler moves the selection
        closeInspector();
    });
    document.addEventListener('keydown', function(e) {
        if (e.key === 'Escape' && inspector) closeInspector();
    });
    window.addEventListener('resize', function() { if (inspector) placeInspector(); });
    // the canvas scrolls inside its own box too
    window.addEventListener('scroll', function() { if (inspector) placeInspector(); }, true);

    function selectedNode() {
        if (!inspector) return null;
        var preview = inspector.el.querySelector('.builder-block-preview');
        if (!preview) return null;
        if (inspector.imgN >= 0) return preview.querySelectorAll('img')[inspector.imgN] || null;
        return preview.querySelectorAll('a')[inspector.linkN] || null;
    }

    function placeInspector() {
        var node = selectedNode();
        if (!node) { closeInspector(); return; }
        document.querySelectorAll('.builder-selected').forEach(function(n) { n.classList.remove('builder-selected'); });
        node.classList.add('builder-selected');
        var r = node.getBoundingClientRect();
        var box = inspector.box;
        var width = box.offsetWidth;
        var left = Math.max(8, Math.min(window.scrollX + r.left, window.scrollX + document.documentElement.clientWidth - width - 8));
        box.style.top = (window.scrollY + r.bottom + 10) + 'px';
        box.style.left = left + 'px';
        // the notch points at the middle of the element when there is room
        var notch = Math.max(14, Math.min(window.scrollX + r.left + Math.min(r.width, 80) / 2 - left, width - 22));
        box.style.setProperty('--notch-x', notch + 'px');
    }

    // After the section re-renders the selected node is a new one: move the
    // outline and the inspector onto it.
    function reanchorInspector(item) {
        if (inspector && inspector.item === item) placeInspector();
    }

    function openInspector(item, el, imgN, linkN) {
        closeInspector();
        var box = document.createElement('div');
        box.className = 'builder-inspector';
        box.setAttribute('role', 'dialog');
        box.addEventListener('mousedown', function(e) { e.stopPropagation(); });
        box.addEventListener('focusin', function() { el.draggable = false; });
        box.addEventListener('focusout', function() { el.draggable = true; });

        var head = document.createElement('div');
        head.className = 'builder-inspector-head';
        var title = document.createElement('span');
        title.textContent = imgN >= 0 ? tr('tpl.b_insp_image', 'Image') : tr('tpl.b_insp_link', 'Link');
        var close = document.createElement('button');
        close.type = 'button';
        close.className = 'builder-icon-btn';
        close.textContent = '✕';
        close.title = tr('tpl.b_insp_close', 'Close (Esc)');
        close.setAttribute('aria-label', close.title);
        close.addEventListener('click', closeInspector);
        head.appendChild(title);
        head.appendChild(close);
        box.appendChild(head);

        function changed() {
            refreshPreview(item, el);
            var code = el.querySelector('.builder-block-code textarea');
            if (code) code.value = item.html;
            refreshPanel(item, el);
            syncViews();
            reanchorInspector(item);
        }

        if (imgN >= 0) {
            var img = sectionFields(item.html).images[imgN];
            var row = document.createElement('div');
            row.className = 'builder-img-row';
            var thumb = document.createElement('img');
            thumb.className = 'builder-thumb';
            thumb.alt = '';
            var setThumb = function(src) { if (isPreviewableSrc(src)) thumb.src = src; else thumb.removeAttribute('src'); };
            setThumb(img && img.src ? img.src.value : '');
            var fields = document.createElement('div');
            fields.className = 'builder-img-fields';
            row.appendChild(thumb);
            row.appendChild(fields);
            box.appendChild(row);
            var srcInput = makeField(fields, tr('tpl.b_panel_src', 'Image address'), img && img.src ? img.src.value : '', function(v) {
                item.html = setImageAttr(item.html, imgN, 'src', v.trim());
                setThumb(v.trim());
                changed();
            }, {mono: true});
            fields.appendChild(imageSourceButtons(function(url) {
                srcInput.value = url;
                item.html = setImageAttr(item.html, imgN, 'src', url);
                setThumb(url);
                changed();
            }));
            makeField(fields, tr('tpl.b_panel_alt', 'Alt text'), img && img.alt ? img.alt.value : '', function(v) {
                item.html = setImageAttr(item.html, imgN, 'alt', v);
                changed();
            });
        }

        if (linkN >= 0) {
            var link = visibleLinks(item.html)[linkN];
            if (link && link.href !== null) {
                var same = visibleLinks(item.html).filter(function(l) { return l.href === link.href; }).length;
                var all = null;
                var hrefInput = makeField(box, imgN >= 0 ? tr('tpl.b_insp_img_link', 'Link of the image') : tr('tpl.b_link_url', 'Link address'), link.href, function(v) {
                    v = v.trim();
                    var cur = visibleLinks(item.html)[linkN];
                    if (!cur || cur.href === v) return;
                    var old = cur.href;
                    var everywhere = all && all.checked;
                    var copies = everywhere ? [] : outlookCopies(item.html, cur);
                    item.html = setHrefs(item.html, v, function(l) {
                        if (everywhere) return l.href === old;
                        // this link and its own Outlook (VML) copy
                        return l.start === cur.start || copies.indexOf(l.start) !== -1;
                    });
                    changed();
                }, {mono: true, placeholder: tr('tpl.b_link_url_ph', 'https://… or {{.ProductURL}}')});
                if (same > 1) {
                    var lab = document.createElement('label');
                    lab.className = 'builder-check';
                    all = document.createElement('input');
                    all.type = 'checkbox';
                    all.checked = true;
                    lab.appendChild(all);
                    lab.appendChild(document.createTextNode(' ' + tr('tpl.b_insp_same', 'Also the other links of this block with this address ({n})', {n: same - 1})));
                    box.appendChild(lab);
                }
                if (imgN < 0) {
                    hrefInput.addEventListener('keydown', function(e) {
                        if (e.key === 'Enter') { e.preventDefault(); hrefInput.blur(); closeInspector(); }
                    });
                    var hint = document.createElement('p');
                    hint.className = 'builder-hint';
                    hint.textContent = tr('tpl.b_insp_text_hint', 'The link text is edited right in the email.');
                    box.appendChild(hint);
                }
            }
        }

        document.body.appendChild(box);
        inspector = {box: box, item: item, el: el, imgN: imgN, linkN: linkN};
        placeInspector();
    }

    // enableCanvasClicks makes links and images of the canvas selectable.
    // Links never navigate. If the preview does not match the source one to
    // one (e.g. markup the browser rearranged), the block panel is the way.
    function enableCanvasClicks(previewEl, item) {
        var anchors = Array.prototype.slice.call(previewEl.querySelectorAll('a'));
        var imgs = Array.prototype.slice.call(previewEl.querySelectorAll('img'));
        var f = sectionFields(item.html);
        var linksOK = anchors.length === f.links.length;
        var imgsOK = imgs.length === f.images.length;
        anchors.forEach(function(a) {
            a.addEventListener('click', function(e) { e.preventDefault(); });
        });
        previewEl.addEventListener('click', function(e) {
            var t = e.target;
            var im = t.closest('img');
            var a = t.closest('a');
            if (!im && !a) return;
            var imgN = im && imgsOK ? imgs.indexOf(im) : -1;
            var linkN = a && linksOK ? anchors.indexOf(a) : -1;
            if (linkN >= 0 && f.links[linkN].href === null) linkN = -1;
            if (imgN < 0 && linkN < 0) return;
            var el = previewEl.closest('.builder-block');
            if (el) openInspector(item, el, imgN, linkN);
        });
        if (imgsOK) imgs.forEach(function(im) { im.classList.add('builder-pickable'); });
        if (linksOK) anchors.forEach(function(a) { a.classList.add('builder-pickable'); });
    }

    // ---- Block panel ----
    // Lists every image, link and text of the block as fields: the quick way
    // to fill a copied product card.
    function togglePanel(item, el) {
        var existing = el.querySelector('.builder-block-panel');
        if (existing) {
            existing.remove();
            delete openPanels[item.uid];
            syncPanelButton(el, false);
            return;
        }
        openPanels[item.uid] = true;
        var panel = buildPanel(item, el);
        var preview = el.querySelector('.builder-block-preview');
        el.insertBefore(panel, preview ? preview.nextSibling : null);
        syncPanelButton(el, true);
        var target = panel.querySelector('input, textarea');
        if (target) target.focus({preventScroll: true});
        panel.scrollIntoView({block: 'nearest', behavior: 'smooth'});
    }

    function syncPanelButton(el, open) {
        var b = el.querySelector('.builder-edit-btn');
        if (!b) return;
        b.classList.toggle('active', open);
        b.setAttribute('aria-expanded', String(open));
    }

    // Rebuilds an open panel after the section changed elsewhere (inline
    // text, HTML editor, inspector), unless the user is typing in it.
    function refreshPanel(item, el) {
        var panel = el.querySelector('.builder-block-panel');
        if (!panel || panel.contains(document.activeElement)) return;
        panel.replaceWith(buildPanel(item, el));
    }

    function refreshPanelNow(item, el) {
        var panel = el.querySelector('.builder-block-panel');
        if (panel) panel.replaceWith(buildPanel(item, el));
    }

    function buildPanel(item, el) {
        var f = sectionFields(item.html);
        var box = document.createElement('div');
        box.className = 'builder-block-panel';
        box.addEventListener('mousedown', function(e) { e.stopPropagation(); });
        box.addEventListener('focusin', function() { el.draggable = false; });
        box.addEventListener('focusout', function() { el.draggable = true; });

        var head = document.createElement('div');
        head.className = 'builder-panel-head';
        var title = document.createElement('span');
        title.className = 'builder-panel-title';
        title.textContent = tr('tpl.b_panel_title', 'Block content');
        var collapse = document.createElement('button');
        collapse.type = 'button';
        collapse.className = 'btn btn-sm btn-secondary';
        collapse.textContent = tr('tpl.b_panel_collapse', 'Collapse');
        collapse.addEventListener('click', function() { togglePanel(item, el); });
        head.appendChild(title);
        head.appendChild(collapse);
        box.appendChild(head);

        function changed() {
            refreshPreview(item, el);
            var code = el.querySelector('.builder-block-code textarea');
            if (code) code.value = item.html;
            syncViews();
            reanchorInspector(item);
        }
        function section(text) {
            var s = document.createElement('fieldset');
            s.className = 'builder-panel-section';
            var lg = document.createElement('legend');
            lg.textContent = text;
            s.appendChild(lg);
            box.appendChild(s);
            return s;
        }

        makeField(box, tr('tpl.b_panel_name', 'Block name (only in the builder)'), item.name || '', function(v) {
            item.name = v;
            var label = el.querySelector('.builder-block-label');
            if (label) label.textContent = v;
        });

        if (f.images.length) {
            var imgSec = section(tr('tpl.b_panel_images', 'Images'));
            f.images.forEach(function(img, n) {
                var row = document.createElement('div');
                row.className = 'builder-img-row';
                var thumb = document.createElement('img');
                thumb.className = 'builder-thumb';
                thumb.alt = '';
                var setThumb = function(src) { if (isPreviewableSrc(src)) thumb.src = src; else thumb.removeAttribute('src'); };
                setThumb(img.src ? img.src.value : '');
                var fields = document.createElement('div');
                fields.className = 'builder-img-fields';
                row.appendChild(thumb);
                row.appendChild(fields);
                imgSec.appendChild(row);
                var srcInput = makeField(fields, tr('tpl.b_panel_src', 'Image address'), img.src ? img.src.value : '', function(v) {
                    item.html = setImageAttr(item.html, n, 'src', v.trim());
                    setThumb(v.trim());
                    changed();
                }, {mono: true});
                fields.appendChild(imageSourceButtons(function(url) {
                    srcInput.value = url;
                    item.html = setImageAttr(item.html, n, 'src', url);
                    setThumb(url);
                    changed();
                }));
                makeField(fields, tr('tpl.b_panel_alt', 'Alt text'), img.alt ? img.alt.value : '', function(v) {
                    item.html = setImageAttr(item.html, n, 'alt', v);
                    changed();
                });
            });
        }

        // Links are grouped by address: a product card links its image, title
        // and button to the same page, and they change together.
        var groups = [], byHref = {};
        f.links.forEach(function(l) {
            if (l.href === null) return;
            var g = byHref[l.href];
            if (!g) { g = byHref[l.href] = {href: l.href, texts: []}; groups.push(g); }
            if (l.text && g.texts.indexOf(l.text) === -1) g.texts.push(l.text);
        });
        if (groups.length) {
            var linkSec = section(tr('tpl.b_panel_links', 'Links'));
            groups.forEach(function(g) {
                makeField(linkSec, g.texts.join(', ') || '—', g.href, function(v, done) {
                    v = v.trim();
                    if (v !== g.href) {
                        var old = g.href;
                        item.html = setHrefs(item.html, v, function(l) { return l.href === old; });
                        g.href = v;
                        changed();
                    }
                    // Two groups now share an address: show them as one
                    if (done && groups.some(function(o) { return o !== g && o.href === g.href; })) refreshPanelNow(item, el);
                }, {mono: true});
            });
        }

        if (f.texts.length) {
            var textSec = section(tr('tpl.b_panel_texts', 'Texts'));
            f.texts.forEach(function(t) {
                var applied = t.value;
                makeField(textSec, '', t.value, function(v, done) {
                    if (v !== applied) {
                        item.html = setText(item.html, t.slot, v);
                        applied = v;
                        changed();
                    }
                    // A text that is now empty or only a variable is no
                    // longer listed: rebuild the panel on leaving the field.
                    if (done && NOT_TEXT_RE.test(v)) refreshPanelNow(item, el);
                }, {multiline: true});
            });
        }

        if (!f.images.length && !groups.length && !f.texts.length) {
            var none = document.createElement('p');
            none.className = 'builder-hint';
            none.textContent = tr('tpl.b_panel_empty', 'This block has no images, links or texts. Its HTML opens with </>.');
            box.appendChild(none);
        }
        return box;
    }

    // renderLinks lists all links of the email grouped by address: changing
    // an address changes it in every link that has it.
    function renderLinks() {
        if (!canvasLinks) return;
        var groups = [];
        var byHref = {};
        canvasBlocks.forEach(function(item) {
            linkTags(item.html).forEach(function(l) {
                if (l.href === null) return;
                var g = byHref[l.href];
                if (!g) {
                    g = byHref[l.href] = {href: l.href, places: []};
                    groups.push(g);
                }
                g.places.push((item.name || '?') + (l.text ? ' — ' + l.text : ''));
            });
        });

        var list = canvasLinks.querySelector('.builder-links-list');
        list.replaceChildren();
        if (!groups.length) {
            var empty = document.createElement('p');
            empty.className = 'text-muted';
            empty.textContent = tr('tpl.b_links_empty', 'There are no links in the email.');
            list.appendChild(empty);
            return;
        }
        groups.forEach(function(g) {
            var row = document.createElement('div');
            row.className = 'builder-link-row';
            var input = document.createElement('input');
            input.type = 'text';
            input.className = 'input';
            input.value = g.href;
            input.spellcheck = false;
            var count = document.createElement('span');
            count.className = 'builder-link-count';
            count.textContent = '\u00d7' + g.places.length;
            var top = document.createElement('div');
            top.className = 'builder-link-row-top';
            top.appendChild(input);
            top.appendChild(count);
            var places = document.createElement('div');
            places.className = 'builder-link-places';
            places.textContent = g.places.join(' · ');
            row.appendChild(top);
            row.appendChild(places);
            list.appendChild(row);

            function apply() {
                var v = input.value.trim();
                if (v === g.href) return;
                canvasBlocks.forEach(function(item) {
                    item.html = setHrefs(item.html, v, function(l) { return l.href === g.href; });
                });
                renderCanvas();
                renderLinks();
            }
            input.addEventListener('change', apply);
            input.addEventListener('keydown', function(e) {
                if (e.key === 'Enter') { e.preventDefault(); input.blur(); }
            });
        });
    }

    function clearDropIndicators() {
        document.querySelectorAll('.builder-block').forEach(function(el) {
            el.style.borderTopColor = '';
            el.style.borderTopWidth = '';
            el.style.borderBottomColor = '';
            el.style.borderBottomWidth = '';
        });
    }

    function makePlaceholderImg(varName, w, h) {
        var svg = '<svg xmlns="http://www.w3.org/2000/svg" width="' + w + '" height="' + h + '">' +
            '<rect width="100%" height="100%" fill="#E4E4E4"/>' +
            '<text x="50%" y="50%" fill="#959595" font-family="Arial" font-size="12" text-anchor="middle" dy=".3em">' +
            varName + '</text></svg>';
        return 'data:image/svg+xml,' + encodeURIComponent(svg);
    }

    function replaceImageVars(html) {
        return html.replace(/(<img[^>]*src=")(\{\{\.\w+\}\})("[^>]*>)/gi, function(match, before, varExpr, after) {
            var varName = varExpr.replace(/\{\{\.|\}\}/g, '');
            var wMatch = match.match(/width[=:]["']?(\d+)/i);
            var hMatch = match.match(/height[=:]["']?(\d+)/i);
            var w = wMatch ? wMatch[1] : '200';
            var h = hMatch ? hMatch[1] : '80';
            return before + makePlaceholderImg(varName, w, h) + after;
        });
    }

    function replaceHrefVars(html) {
        // Only match a standalone `href` attribute (preceded by whitespace inside
        // a tag), not longer attribute names like `data-href` or `xlink:href`.
        return html.replace(/(\s)href\s*=\s*(['"])\s*\{\{\s*\.\w+(?:\.\w+)*\s*\}\}\s*\2/gi, '$1href=$2#$2');
    }

    function replaceTextVars(html) {
        // Support nested/dotted paths like {{.User.Email}} and optional
        // internal whitespace like {{ .Name }}. Tags are skipped to avoid
        // wrapping placeholders that live inside attributes.
        return html.replace(/<[^>]*>|\{\{\s*\.(\w+(?:\.\w+)*)\s*\}\}/g, function(match, varName) {
            if (match[0] === '<') return match; // a tag — leave untouched
            // Not editable: the caret cannot land inside the chip, so text
            // typed next to a variable stays outside it.
            return '<span data-placeholder="' + varName + '" contenteditable="false" style="background:#E4E4E4;color:#959595;padding:1px 4px;border-radius:3px;font-size:12px;">' + varName + '</span>';
        });
    }

    function canonicalText(node) {
        var parts = [];
        node.childNodes.forEach(function(c) {
            if (c.nodeType === 3) parts.push(c.nodeValue);
            else if (c.nodeType === 1) {
                if (c.dataset && c.dataset.placeholder) {
                    // Text that still got into the chip (e.g. typed with the
                    // caret at its edge) is kept on the matching side.
                    var name = c.dataset.placeholder, t = c.textContent, at = t.indexOf(name);
                    if (at === -1) parts.push('{{.' + name + '}}');
                    else parts.push(t.slice(0, at) + '{{.' + name + '}}' + t.slice(at + name.length));
                }
                else if (c.tagName === 'BR') parts.push('\n');
                else parts.push(c.textContent);
            }
        });
        return parts.join('');
    }

    function applyTestValues(html) {
        var testValues = JSON.parse(localStorage.getItem('sendry_test_values') || '{}');
        for (var key in testValues) {
            if (testValues[key]) {
                html = html.split('{{.' + key + '}}').join(testValues[key]);
            }
        }
        return html;
    }

    // safeFragment parses block HTML for the canvas, which lives in the panel
    // page itself (inline editing needs it there), and drops everything that
    // can run code: script-like elements, on* handlers, javascript: URLs.
    var UNSAFE_TAGS = 'script,iframe,frame,frameset,object,embed,applet,base,link,meta,form,noscript,template';
    var URL_ATTRS = {href: 1, src: 1, action: 1, formaction: 1, xlink_href: 1, background: 1, poster: 1};
    function safeFragment(html) {
        var t = document.createElement('template');
        t.innerHTML = html;
        t.content.querySelectorAll(UNSAFE_TAGS).forEach(function(n) { n.remove(); });
        t.content.querySelectorAll('*').forEach(function(n) {
            Array.prototype.slice.call(n.attributes).forEach(function(a) {
                var name = a.name.toLowerCase();
                var val = a.value.replace(/[\s\u0000-\u001f]+/g, '').toLowerCase();
                if (name.indexOf('on') === 0 ||
                    (URL_ATTRS[name.replace(':', '_')] && /^(javascript|vbscript|data:text\/html)/.test(val)) ||
                    name === 'srcdoc') {
                    n.removeAttribute(a.name);
                }
            });
        });
        return t.content;
    }

    function previewHTML(html) {
        html = applyTestValues(html);
        html = replaceImageVars(html);
        html = replaceHrefVars(html);
        html = replaceTextVars(html);
        return html;
    }

    var inlineEditTimers = {};

    if (!window.__inlineEditGuard) {
        window.__inlineEditGuard = true;
        document.addEventListener('mousedown', function(e) {
            var t = e.target;
            if (t && t.nodeType === 1 && t.closest && t.closest('[contenteditable="true"]')) {
                var blockEl = t.closest('.builder-block');
                if (blockEl) blockEl.draggable = false;
                e.stopPropagation();
            }
        }, true);
        document.addEventListener('focusout', function(e) {
            var t = e.target;
            if (t && t.getAttribute && t.getAttribute('contenteditable') === 'true') {
                var blockEl = t.closest && t.closest('.builder-block');
                if (blockEl) blockEl.draggable = true;
            }
        }, true);
    }

    function bindEditable(el, original, item, previewEl, srcIndex, source) {
        el.setAttribute('contenteditable', 'true');
        el.setAttribute('spellcheck', 'false');
        el.dataset.originalText = original;
        el.dataset.originalSource = source !== undefined ? source : original; // the form found in the source
        if (srcIndex !== undefined && srcIndex >= 0) el.dataset.sourceIndex = String(srcIndex);
        el.addEventListener('mousedown', function(e) { e.stopPropagation(); });
        el.addEventListener('focus', function() {
            var blockEl = el.closest('.builder-block');
            if (blockEl) blockEl.draggable = false;
        });
        el.addEventListener('input', function() { scheduleInlineSave(item, previewEl); });
        el.addEventListener('blur', function() {
            var blockEl = el.closest('.builder-block');
            if (blockEl) blockEl.draggable = true;
            scheduleInlineSave(item, previewEl, true);
        });
        el.addEventListener('keydown', function(e) {
            if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); el.blur(); }
        });
    }

    function enableInlineEdit(previewEl, item) {
        var cursor = 0;
        // The source may hold the text escaped (5 &gt; 3, as typed text is
        // saved): bind the node to whichever form is there.
        var locate = function(text) {
            var forms = [text, encodeText(text)];
            for (var f = 0; f < forms.length; f++) {
                var at = item.html.indexOf(forms[f], cursor);
                if (at === -1) continue;
                cursor = at + forms[f].length;
                locate.src = forms[f];
                return at;
            }
            return -1;
        };
        previewEl.querySelectorAll('td, th, span, p, h1, h2, h3, h4, h5, h6, li, a, b, strong, i, em').forEach(function(node) {
            if (node.dataset && node.dataset.placeholder) return;
            if (node.dataset && node.dataset.inlineText) return;
            if (node.dataset && node.dataset.inlineDone) return;
            // Skip nodes whose ancestor was already turned into a contenteditable
            // region (e.g. an <a> inside a <td>): making a descendant editable
            // too would create overlapping edit zones and break source-index
            // mapping during saveInlineEdit.
            if (node.parentNode && node.parentNode.closest && node.parentNode.closest('[contenteditable="true"]')) return;
            var mixed = false;
            var blocksParent = false;
            for (var c = 0; c < node.children.length; c++) {
                var ch = node.children[c];
                if (ch.tagName === 'BR') continue;
                if (ch.tagName === 'IMG' || ch.tagName === 'A') { mixed = true; continue; }
                if (ch.dataset && ch.dataset.placeholder) continue;
                blocksParent = true;
                break;
            }
            if (blocksParent) return;

            if (mixed) {
                Array.prototype.slice.call(node.childNodes).forEach(function(ch) {
                    if (ch.nodeType === 3) {
                        var raw = ch.nodeValue;
                        var trimmed = raw && raw.trim();
                        if (!trimmed) return;
                        var at = locate(trimmed);
                        if (at === -1) return;
                        var span = document.createElement('span');
                        span.dataset.inlineText = '1';
                        span.textContent = raw;
                        ch.parentNode.replaceChild(span, ch);
                        bindEditable(span, trimmed, item, previewEl, at, locate.src);
                    } else if (ch.nodeType === 1 && ch.tagName === 'A') {
                        var aText = canonicalText(ch).trim();
                        if (!aText) return;
                        var aAt = locate(aText);
                        if (aAt === -1) return;
                        bindEditable(ch, aText, item, previewEl, aAt, locate.src);
                        ch.dataset.inlineDone = '1';
                    }
                });
                return;
            }

            var canonical = canonicalText(node);
            var trimmed = canonical.trim();
            if (!trimmed) return;
            var at = locate(trimmed);
            if (at === -1) return;
            bindEditable(node, trimmed, item, previewEl, at, locate.src);
        });
    }

    function scheduleInlineSave(item, previewEl, immediate) {
        clearTimeout(inlineEditTimers[item.uid]);
        var delay = immediate ? 0 : 700;
        inlineEditTimers[item.uid] = setTimeout(function() { saveInlineEdit(item, previewEl); }, delay);
    }

    function saveInlineEdit(item, previewEl) {
        var newSourceHTML = item.html;
        var changes = 0;

        var edits = [];
        previewEl.querySelectorAll('[contenteditable="true"]').forEach(function(node) {
            var original = node.dataset.originalText;
            var current = canonicalText(node).trim();
            // Chrome types a space next to a variable chip as a non-breaking
            // one; keep it plain unless the text already had such spaces.
            if (original !== undefined && original.indexOf('\u00a0') === -1) current = current.replace(/\u00a0/g, ' ');
            if (original === undefined || original === current) return;
            var origPh = (original.match(/\{\{/g) || []).length;
            var curPh = (current.match(/\{\{/g) || []).length;
            if (origPh !== curPh) return;
            // The source holds the text escaped: look up and write that form
            var src = node.dataset.originalSource !== undefined ? node.dataset.originalSource : original;
            var idx = -1;
            if (node.dataset.sourceIndex !== undefined) {
                var si = parseInt(node.dataset.sourceIndex, 10);
                if (si >= 0 && item.html.substr(si, src.length) === src) idx = si;
            }
            if (idx === -1) idx = item.html.indexOf(src);
            if (idx === -1) return;
            edits.push({ idx: idx, original: src, current: encodeText(current), text: current, node: node });
        });

        edits.sort(function(a, b) { return a.idx - b.idx; });
        var offset = 0;
        edits.forEach(function(e) {
            var pos = e.idx + offset;
            newSourceHTML = newSourceHTML.slice(0, pos) + e.current + newSourceHTML.slice(pos + e.original.length);
            offset += e.current.length - e.original.length;
            e.node.dataset.originalText = e.text;
            e.node.dataset.originalSource = e.current;
            changes++;
        });

        if (changes > 0) {
            var recur = 0;
            previewEl.querySelectorAll('[contenteditable="true"]').forEach(function(node) {
                if (node.dataset.sourceIndex === undefined) return;
                var t = node.dataset.originalSource !== undefined ? node.dataset.originalSource : node.dataset.originalText;
                if (t === undefined) return;
                var at = newSourceHTML.indexOf(t, recur);
                if (at === -1) return;
                node.dataset.sourceIndex = String(at);
                recur = at + t.length;
            });
        }
        if (changes === 0 || newSourceHTML === item.html) return;
        // Only this email's copy of the block changes
        item.html = newSourceHTML;
        var blockEl = previewEl.closest('.builder-block');
        if (blockEl) {
            var code = blockEl.querySelector('.builder-block-code textarea');
            if (code) code.value = item.html;
            refreshPanel(item, blockEl);
        }
        syncViews();
    }

    function spacerRow(height, color) {
        var bgAttr = '', bgInline = '';
        if (color) {
            bgAttr = ' bgcolor="' + color + '"';
            bgInline = 'background-color:' + color + ';';
        }
        return '<tr><td height="' + height + '"' + bgAttr +
            ' style="font-size:0;line-height:0;height:' + height + 'px;' + bgInline + '">&nbsp;</td></tr>';
    }

    function readContainerSettings() {
        var radiusEl = document.getElementById('container-radius');
        var radiusTopEl = document.getElementById('container-radius-top');
        var radiusBotEl = document.getElementById('container-radius-bottom');
        var transEl = document.getElementById('container-transparent');
        var widthEl = document.getElementById('container-width');
        var padVEl = document.getElementById('container-padding-v');
        var padHEl = document.getElementById('container-padding-h');
        var pageBgEl = document.getElementById('page-background');
        var pageBgTransEl = document.getElementById('page-background-transparent');
        var radius = radiusEl ? parseInt(radiusEl.value, 10) : 8;
        if (isNaN(radius) || radius < 0) radius = 0;
        var radiusTop = radiusTopEl ? parseInt(radiusTopEl.value, 10) : 0;
        if (isNaN(radiusTop) || radiusTop < 0) radiusTop = 0;
        var radiusBot = radiusBotEl ? parseInt(radiusBotEl.value, 10) : 0;
        if (isNaN(radiusBot) || radiusBot < 0) radiusBot = 0;
        var width = widthEl ? parseInt(widthEl.value, 10) : 600;
        if (isNaN(width) || width < 320) width = 600;
        var padV = padVEl ? parseInt(padVEl.value, 10) : 20;
        if (isNaN(padV) || padV < 0) padV = 0;
        var padH = padHEl ? parseInt(padHEl.value, 10) : 0;
        if (isNaN(padH) || padH < 0) padH = 0;
        var transparent = !!(transEl && transEl.checked);
        var pageBG = (pageBgEl && pageBgEl.value) ? pageBgEl.value : '#F5F5F5';
        if (pageBgTransEl && pageBgTransEl.checked) pageBG = 'transparent';
        return {
            radius: radius,
            radiusTop: radiusTop,
            radiusBot: radiusBot,
            transparent: transparent,
            width: width,
            paddingV: padV,
            paddingH: padH,
            pageBG: pageBG
        };
    }

    function wrapBlockShell(inner, radius, padV, padH, background) {
        radius = radius || 0; padV = padV || 0; padH = padH || 0;
        var bg = (background || '').trim();
        if (!bg && radius > 0) bg = '#FEFFFE';
        if (radius <= 0 && padV <= 0 && padH <= 0 && !bg) return inner;
        var tableStyles = ['width:100%', 'border-collapse:separate'];
        if (radius > 0) tableStyles.push('border-radius:' + radius + 'px', 'overflow:hidden');
        if (bg) tableStyles.push('background-color:' + bg);
        var tableStyle = tableStyles.join(';') + ';';
        var contentTdStyle = 'padding:' + padV + 'px ' + padH + 'px;';
        var trimmed = inner.replace(/^[\s]+/, '').toLowerCase();
        if (trimmed.indexOf('<table') === 0) {
            return '<tr><td style="padding:0;"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="' + tableStyle + '"><tr><td style="' + contentTdStyle + '">' + inner + '</td></tr></table></td></tr>';
        }
        return '<tr><td style="padding:0;"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="' + tableStyle + '"><tr><td style="' + contentTdStyle + '"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="border-collapse:collapse;width:100%;">' + inner + '</table></td></tr></table></td></tr>';
    }

    function applyWrapper(blocksHtml, settings) {
        var containerBG = settings.transparent ? 'transparent' : '#FEFFFE';
        var top = settings.radiusTop > 0 ? settings.radiusTop : settings.radius;
        var bot = settings.radiusBot > 0 ? settings.radiusBot : settings.radius;
        var radiusShorthand = top + 'px ' + top + 'px ' + bot + 'px ' + bot + 'px';
        var html = wrapper
            .split('{{CONTAINER_RADIUS}}').join(radiusShorthand)
            .split('{{CONTAINER_WIDTH}}').join(String(settings.width))
            .split('{{CONTAINER_PADDING_V}}').join(String(settings.paddingV))
            .split('{{CONTAINER_PADDING_H}}').join(String(settings.paddingH))
            .split('{{CONTAINER_BG}}').join(containerBG)
            .split('{{PAGE_BG}}').join(settings.pageBG || '#F5F5F5');
        var placeholder = '{{BLOCKS}}';
        var idx = html.indexOf(placeholder);
        if (idx !== -1) {
            return html.substring(0, idx) + blocksHtml + html.substring(idx + placeholder.length);
        }
        return blocksHtml;
    }

    function assembleHTML() {
        if (canvasBlocks.length === 0) return '';

        var settings = readContainerSettings();
        var parts = [];
        canvasBlocks.forEach(function(b, i) {
            var cond = (b.condition || '').trim();
            if (cond) parts.push('{{if .' + cond + '}}');
            parts.push(wrapBlockShell(b.html, b.borderRadius || 0, b.paddingV || 0, b.paddingH || 0, b.background || ''));
            var isLast = (i === canvasBlocks.length - 1);
            if (!isLast && b.gapHeight > 0) {
                parts.push(spacerRow(b.gapHeight, b.gapColor || ''));
            }
            if (cond) parts.push('{{end}}');
        });
        return applyWrapper(parts.join('\n'), settings);
    }

    function extractVariables() {
        var html = assembleHTML();
        return JSON.stringify(buildSkeleton(html), null, 2);
    }

    var KEYWORDS = {end:1, else:1, with:1, range:1, if:1, block:1, define:1, template:1};

    function sampleValueFor(name) {
        var low = name.toLowerCase();
        if (low.indexOf('email') !== -1) return 'user@example.com';
        if (low.indexOf('url') !== -1 || low.indexOf('link') !== -1) return 'https://example.com';
        if (low.indexOf('phone') !== -1) return '+7 999 123-45-67';
        if (low.indexOf('year') !== -1) return '2026';
        if (low.indexOf('date') !== -1) return '2026-01-01';
        if (low.indexOf('price') !== -1 || low.indexOf('amount') !== -1 || low.indexOf('total') !== -1 || low.indexOf('sum') !== -1) return '100 ₽';
        if (low.indexOf('percent') !== -1) return '10%';
        if (low.indexOf('quantity') !== -1 || low.indexOf('count') !== -1) return '1';
        if (low.indexOf('number') !== -1 || /id$/.test(low)) return '12345';
        return 'Sample ' + name;
    }

    function buildSkeleton(body) {
        var out = {};
        collectVars(body, out);
        return out;
    }

    var IDENT = '[A-Za-z_][A-Za-z0-9_]*';
    var IDENT_PATH = IDENT + '(?:\\.' + IDENT + ')*';

    function setNestedKey(out, path, value) {
        var parts = path.split('.');
        var cur = out;
        for (var i = 0; i < parts.length - 1; i++) {
            var p = parts[i];
            if (Array.isArray(cur[p])) return;
            if (typeof cur[p] !== 'object' || cur[p] === null) {
                cur[p] = {};
            }
            cur = cur[p];
        }
        var leaf = parts[parts.length - 1];
        if (!(leaf in cur)) cur[leaf] = value;
    }

    function lastSegment(path) {
        var i = path.lastIndexOf('.');
        return i >= 0 ? path.slice(i + 1) : path;
    }

    function collectVars(body, out) {
        var stripped = stripTopLevelRangesJS(body, out);
        var ifRE = new RegExp('\\{\\{\\s*if\\s+\\.?(' + IDENT_PATH + ')\\s*\\}\\}', 'g');
        var m;
        while ((m = ifRE.exec(stripped)) !== null) {
            if (KEYWORDS[m[1]]) continue;
            setNestedKey(out, m[1], sampleValueFor(lastSegment(m[1])));
        }
        var varRE = new RegExp('\\{\\{\\s*\\.?(' + IDENT_PATH + ')\\s*\\}\\}', 'g');
        while ((m = varRE.exec(stripped)) !== null) {
            if (KEYWORDS[m[1]]) continue;
            setNestedKey(out, m[1], sampleValueFor(lastSegment(m[1])));
        }
    }

    function rewriteRangeVar(body, name) {
        var fieldRE = new RegExp('\\$' + name + '\\.', 'g');
        var rebinds = [];
        return body.replace(/\{\{[\s\S]*?\}\}/g, function(action) {
            var out = rebinds.indexOf(true) === -1 ? action.replace(fieldRE, '.') : action;
            var m = action.match(/^\{\{-?\s*([a-z]+)\b/);
            var kw = m ? m[1] : '';
            if (kw === 'range' || kw === 'with') rebinds.push(true);
            else if (kw === 'if' || kw === 'block' || kw === 'define') rebinds.push(false);
            else if (kw === 'end') rebinds.pop();
            return out;
        });
    }

    function collectVarFields(body, name, out) {
        var refRE = new RegExp('\\$' + name + '\\.(' + IDENT_PATH + ')', 'g');
        (body.match(/\{\{[\s\S]*?\}\}/g) || []).forEach(function(action) {
            var m;
            while ((m = refRE.exec(action)) !== null) {
                setNestedKey(out, m[1], sampleValueFor(lastSegment(m[1])));
            }
        });
    }

    function usesBareVar(body, name) {
        return new RegExp('\\{\\{\\s*\\$' + name + '\\s*\\}\\}').test(body);
    }

    function stripTopLevelRangesJS(body, out) {
        var rangeOpenRE = new RegExp('^\\{\\{\\s*range\\s+(?:\\$(' + IDENT + ')\\s*(?:,\\s*\\$(' + IDENT + ')\\s*)?:=\\s*)?\\.?(' + IDENT_PATH + ')\\s*\\}\\}$');
        var anyOpenRE  = /\{\{\s*(range|if|with|block|define)\b[^}]*\}\}/g;
        var endRE      = /\{\{\s*end\s*\}\}/g;
        var sb = '';
        var i = 0;
        while (i < body.length) {
            var open = body.indexOf('{{', i);
            if (open < 0) { sb += body.slice(i); break; }
            sb += body.slice(i, open);
            var close = body.indexOf('}}', open);
            if (close < 0) { sb += body.slice(open); break; }
            close += 2;
            var action = body.slice(open, close);
            var rm = action.match(rangeOpenRE);
            if (!rm) { sb += action; i = close; continue; }
            var depth = 1, pos = close;
            while (pos < body.length) {
                anyOpenRE.lastIndex = pos;
                endRE.lastIndex = pos;
                var nextOpen = anyOpenRE.exec(body);
                var nextEnd  = endRE.exec(body);
                if (!nextEnd) { depth = -1; break; }
                if (nextOpen && nextOpen.index < nextEnd.index) {
                    depth++;
                    pos = nextOpen.index + nextOpen[0].length;
                } else {
                    depth--;
                    if (depth === 0) {
                        var elemVar = rm[2] || rm[1] || '';
                        var listName = rm[3];
                        var inner = body.slice(close, nextEnd.index);
                        var element = {};
                        if (elemVar) {
                            collectVars(rewriteRangeVar(inner, elemVar), element);
                            collectVarFields(inner, elemVar, element);
                        } else {
                            collectVars(inner, element);
                        }
                        if (elemVar && Object.keys(element).length === 0 && usesBareVar(inner, elemVar)) {
                            setNestedKey(out, listName, [sampleValueFor(lastSegment(listName))]);
                        } else {
                            setNestedKey(out, listName, [element]);
                        }
                        i = nextEnd.index + nextEnd[0].length;
                        break;
                    }
                    pos = nextEnd.index + nextEnd[0].length;
                }
            }
            if (depth !== 0) { sb += action; i = close; }
        }
        return sb;
    }

    function updatePreview() {
        var html = assembleHTML();
        if (!html) {
            previewFrame.innerHTML = '<div style="padding:40px; text-align:center; color:#999;">' + tr('tpl.b_add_blocks_preview', 'Add blocks to see preview') + '</div>';
            return;
        }

        previewFrame.innerHTML = '<div style="padding:40px; text-align:center; color:#999;">' + tr('tpl.rendering', 'Rendering…') + '</div>';

        var data = Object.assign({}, builderSampleData());
        var testValues = JSON.parse(localStorage.getItem('sendry_test_values') || '{}');
        Object.assign(data, testValues);
        var dataTa = document.getElementById('builder-preview-data');
        var statusEl = document.getElementById('builder-preview-status');
        if (statusEl) { statusEl.textContent = ''; statusEl.style.color = ''; }
        if (dataTa && dataTa.value.trim()) {
            try {
                Object.assign(data, JSON.parse(dataTa.value));
            } catch (e) {
                if (statusEl) {
                    statusEl.textContent = tr('tpl.b_json_error', 'JSON parse error') + ': ' + e.message;
                    statusEl.style.color = 'crimson';
                }
                // e.message quotes the input: text only
                var pre = document.createElement('pre');
                pre.style.cssText = 'padding:1rem; color:crimson;';
                pre.textContent = tr('tpl.b_json_error', 'JSON parse error') + ': ' + e.message;
                previewFrame.replaceChildren(pre);
                return;
            }
        }

        fetch('/builder/render-preview', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            credentials: 'same-origin',
            body: JSON.stringify({html: html, preheader: (document.getElementById('preheader') || {}).value || '', data: data})
        }).then(function(r) {
            if (!r.ok) return r.text().then(function(t) { throw new Error(t); });
            return r.text();
        }).then(function(rendered) {
            previewFrame.innerHTML = '';
            var iframe = document.createElement('iframe');
            var frameWidth = previewFrame.style.width || '600px';
            iframe.style.width = frameWidth;
            iframe.style.border = 'none';
            iframe.style.minHeight = '400px';
            iframe.style.display = 'block';
            iframe.style.margin = '0 auto';
            // No allow-scripts: template HTML must not run on the panel origin.
            // allow-same-origin only lets us read the height of the document.
            iframe.setAttribute('sandbox', 'allow-same-origin');
            iframe.addEventListener('load', function() {
                try { iframe.style.height = iframe.contentDocument.documentElement.scrollHeight + 'px'; }
                catch(e) {}
            });
            iframe.srcdoc = rendered;
            previewFrame.appendChild(iframe);
            if (statusEl) {
                statusEl.textContent = tr('tpl.b_rendered', 'Rendered');
                statusEl.style.color = 'var(--text-muted)';
            }
        }).catch(function(err) {
            var pre = document.createElement('pre');
            pre.style.cssText = 'padding:1rem; color:crimson; white-space:pre-wrap;';
            pre.textContent = err.message;
            previewFrame.innerHTML = '';
            previewFrame.appendChild(pre);
            if (statusEl) {
                statusEl.textContent = tr('common.error', 'Error');
                statusEl.style.color = 'crimson';
            }
        });
    }

    function builderSampleData() {
        return buildSkeleton(assembleHTML());
    }

    function updateCode() {
        codeOutput.value = assembleHTML();
    }

    var btnPreviewRender = document.getElementById('btn-preview-render');
    if (btnPreviewRender) {
        btnPreviewRender.addEventListener('click', updatePreview);
    }

    ['container-radius', 'container-radius-top', 'container-radius-bottom', 'container-transparent', 'container-width', 'container-padding-v', 'container-padding-h', 'page-background', 'page-background-transparent'].forEach(function(id) {
        var el = document.getElementById(id);
        if (!el) return;
        var evt = (el.type === 'checkbox') ? 'change' : 'input';
        el.addEventListener(evt, function() {
            if (canvasPreview && canvasPreview.style.display !== 'none') updatePreview();
            if (canvasCode && canvasCode.style.display !== 'none') updateCode();
        });
    });

    document.getElementById('btn-clear').addEventListener('click', function() {
        if (canvasBlocks.length === 0) return;
        if (!confirm(tr('tpl.b_confirm_clear', 'Remove all blocks?'))) return;
        canvasBlocks = [];
        renderCanvas();
    });

    form.addEventListener('submit', function(e) {
        var html = assembleHTML();
        if (!html) {
            e.preventDefault();
            alert(tr('tpl.b_need_block', 'Please add at least one block to the email.'));
            return;
        }
        htmlHidden.value = html;
        variablesHidden.value = extractVariables();
        sectionsHidden.value = JSON.stringify(canvasBlocks.map(function(b) {
            return {
                name: b.name || '',
                source_block_id: b.sourceBlockId || '',
                html: b.html,
                border_radius: b.borderRadius || 0,
                padding_v: b.paddingV || 0,
                padding_h: b.paddingH || 0,
                background: b.background || '',
                gap_height: b.gapHeight || 0,
                gap_color: b.gapColor || '',
                condition: (b.condition || '').trim()
            };
        }));
    });

    // Re-render dynamic labels once translations are ready and when the language is switched.
    document.addEventListener('DOMContentLoaded', function() { renderCanvas(); });
    document.querySelectorAll('.lang-btn').forEach(function(btn) {
        btn.addEventListener('click', function() { setTimeout(renderCanvas, 0); });
    });
})();
