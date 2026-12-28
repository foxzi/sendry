// Tables loaded as a whole (queue, DLQ): search, sorting and pages in the browser.
// table[data-table-pages] with th.sortable[data-col]; the search field and the
// [data-table-pager] switch are looked up in the same .card.
(function() {
    var PAGE_SIZE = 25;

    document.querySelectorAll('table[data-table-pages]').forEach(function(table) {
        var card = table.closest('.card');
        var search = card.querySelector('input[type="search"]');
        var pager = card.querySelector('[data-table-pager]');
        var tbody = table.querySelector('tbody');
        var rows = Array.from(tbody.querySelectorAll('tr'));
        var page = 1;

        function show() {
            var q = search ? search.value.trim().toLowerCase() : '';
            var found = rows.filter(function(row) {
                return row.textContent.toLowerCase().indexOf(q) !== -1;
            });
            var pages = Math.max(Math.ceil(found.length / PAGE_SIZE), 1);
            page = Math.min(Math.max(page, 1), pages);
            var visible = new Set(found.slice((page - 1) * PAGE_SIZE, page * PAGE_SIZE));
            rows.forEach(function(row) { row.style.display = visible.has(row) ? '' : 'none'; });

            pager.hidden = pages < 2;
            pager.querySelector('[data-page-now]').textContent = page;
            pager.querySelector('[data-page-total]').textContent = pages;
            pager.querySelector('[data-page-step="-1"]').hidden = page === 1;
            pager.querySelector('[data-page-step="1"]').hidden = page === pages;
        }

        pager.addEventListener('click', function(e) {
            var btn = e.target.closest('[data-page-step]');
            if (!btn) return;
            page += Number(btn.dataset.pageStep);
            show();
            var top = card.getBoundingClientRect().top;
            if (top < 0 || top > window.innerHeight / 2) card.scrollIntoView({ behavior: 'smooth' });
        });

        if (search) {
            search.addEventListener('input', function() {
                page = 1;
                show();
            });
        }

        var headers = table.querySelectorAll('th.sortable');
        var sortDir = {};
        headers.forEach(function(th) {
            th.style.cursor = 'pointer';
            th.addEventListener('click', function() {
                var col = Number(th.dataset.col);
                var dir = sortDir[col] === 'asc' ? 'desc' : 'asc';
                sortDir[col] = dir;
                headers.forEach(function(h) { h.classList.remove('sort-asc', 'sort-desc'); });
                th.classList.add(dir === 'asc' ? 'sort-asc' : 'sort-desc');
                rows.sort(function(a, b) {
                    var cmp = a.cells[col].textContent.trim().localeCompare(b.cells[col].textContent.trim());
                    return dir === 'asc' ? cmp : -cmp;
                });
                rows.forEach(function(row) { tbody.appendChild(row); });
                page = 1;
                show();
            });
        });

        show();
    });
})();
