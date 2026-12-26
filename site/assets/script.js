function toggleTheme() {
  const root = document.documentElement;
  const theme = root.classList.contains("dark") ? "light" : "dark";

  root.classList.toggle("dark");
  try {
    localStorage.setItem("theme", theme);
  } catch (e) {
    // the browser blocks storage for the site: the choice lasts until the next page
  }

  // the demo widget starts in this theme when its script is still loading
  if (window.remark_config) {
    window.remark_config.theme = theme;
  }
  if (window.REMARK42) {
    window.REMARK42.changeTheme(theme);
  }
}
