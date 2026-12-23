// Runs before first paint so a forced theme does not flash. A file, not inline, because of the CSP.
try {
  const theme = localStorage.getItem('lens.theme')
  if (theme === 'light' || theme === 'dark') document.documentElement.dataset.theme = theme
} catch {}
