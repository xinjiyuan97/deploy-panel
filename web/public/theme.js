/*
 * Applies the saved theme before first paint.
 *
 * This lives in an external file rather than an inline <script> because the
 * panel serves `default-src 'self'` with no `unsafe-inline` — an inline script
 * is blocked, and the one thing this code exists to prevent (a white flash on
 * every load for dark-mode users) is exactly what happens when it does not run.
 * Loading it from the same origin keeps the CSP strict and still runs before
 * React mounts.
 */
;(function () {
  try {
    var saved = localStorage.getItem('panel-theme')
    var dark =
      saved === 'dark' ||
      (saved !== 'light' && window.matchMedia('(prefers-color-scheme: dark)').matches)
    if (dark) document.documentElement.classList.add('dark')
  } catch (e) {
    /* private browsing: fall back to the light theme */
  }
})()
