// Finicky — picks the browser (and Chrome profile) for every link opened on this Mac,
// including the ones a Lima VM hands over through url-opener. Installed from the
// Brewfile; make it the default browser once (Finicky offers on first launch).
// Docs: https://github.com/johnste/finicky/wiki
//
// Chrome profiles go by their display name or their directory, e.g. "Default",
// "Profile 2" — chrome://version shows the directory as "Profile Path".
// Until handlers are added, everything goes to Chrome's last-used profile as before.
export default {
  defaultBrowser: "Google Chrome",
  handlers: [
    // HSG (Universität St. Gallen) — the bare domain and every subdomain.
    { match: ["unisg.ch/*", "*.unisg.ch/*"],
      browser: { name: "Google Chrome", profile: "HSG" } },
  ],
};
