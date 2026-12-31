# Writing a plugin

A plugin is a directory with a `manifest.json` and a JavaScript file. It extends
dlm for sites the built-in engines cannot handle: turning a page link into the
file's real URL, getting a fresh link when one expires, and reacting when a
download starts, fails or finishes.

```sh
dlm plugin install ./my-plugin          # or an https:// git URL, with --ref
dlm plugin list
dlm plugin disable my-plugin
```

A plugin runs inside the daemon. It can only reach the hosts its manifest lists, but
it still decides what links your downloads use: install plugins you trust.

## Manifest

```json
{
  "name": "example-host",
  "version": "1.0.0",
  "title": "Example video host",
  "description": "Resolves example.com watch pages to files",
  "main": "index.js",
  "hooks": {
    "resolve": {"match": ["https://*.example.com/watch/*"]},
    "refresh": {"match": ["https://*.example.com/*", "https://cdn.example.net/*"]},
    "done":    {}
  },
  "net": ["api.example.com", "*.cdn.example.net"],
  "timeout": "15s"
}
```

| Field | |
|---|---|
| `name` | Lower-case letters, digits and dashes; names the plugin. |
| `version` | Any string. |
| `main` | The script, relative to the plugin directory; default `index.js`. |
| `hooks` | The hooks the script implements. `match` limits a hook to links matching a pattern where `*` stands for any text; no `match` means every link. |
| `net` | Hosts `dlm.http` may contact (`api.example.com` or `*.example.com`). Empty: no network. |
| `timeout` | Longest a single call may run (default 10s, at most 60s). |
| `config` | Settings the user fills in; see [Settings](#settings). |
| `browser` | `true` lets the script open web pages in the headless browser; see [Pages that need a browser](#pages-that-need-a-browser). |

A hook may take its patterns from a setting instead of `match`:
`"resolve": {"matchConfig": "rules.patterns"}` names a `stringList` setting, or a
`stringList` column of a `list`. See [Settings](#settings).

## Script

The script runs once when the plugin starts and registers its handlers:

```js
dlm.on("resolve", function (ctx) {
  const page = dlm.http.get("https://api.example.com/v1/video?u=" + encodeURIComponent(ctx.url)).json();
  if (!page.file) return null;                       // not mine: let other plugins try
  return {url: page.file, name: page.title + ".mp4", referrer: ctx.url, headers: {"X-Token": page.token}};
});

dlm.on("refresh", function (ctx) {
  // ctx.task has the task; ctx.url is the link that expired
  const page = dlm.http.get("https://api.example.com/v1/video?u=" + encodeURIComponent(ctx.pageUrl)).json();
  return {url: page.file};
});

dlm.on("done", function (ctx) {
  dlm.log.info("finished", ctx.task.name);
  dlm.storage.set("last", ctx.task.name);
});
```

### Hooks

| Hook | When | Receives | Returns |
|---|---|---|---|
| `resolve` | a download is added (or looked up) with a plain link | `{url, originalUrl, pageUrl, referrer, headers}` | `null` (not handled), `{url, name, referrer, userAgent, headers, mirrors, mediaHint, streamKind}`, `{title, links}` or `{error}` |
| `refresh` | the link of a task expired and the `plugin` refresh strategy runs | the same, plus `task` | one `{url, ...}` as for `resolve` |
| `start`, `error`, `done` | a task begins running, fails, completes | `{event, task}` | nothing (errors are only logged) |

`task` is `{id, name, url, originalUrl, pageUrl, queueId, dir, size, downloaded,
status, error: {code, message, retryable}}`. Plugins are tried in name order and the
first `resolve` that returns a link wins; a plugin that throws is logged and skipped,
so a broken plugin never stops a download. A resolved task keeps the page link as its
`originalUrl` and `pageUrl`, which is what refresh starts from. To use the plugin
refresh, list `plugin` in the `refresh.strategies` setting, for example
`dlm settings set 'refresh.strategies=["origin-redirect","plugin"]'`.

### API

| | |
|---|---|
| `dlm.on(hook, fn)` | Register the handler of a hook declared in the manifest. |
| `dlm.log.debug/info/warn/error(...)` | Write to the daemon log. |
| `dlm.http.get(url, {headers, timeout})` | Synchronous request. |
| `dlm.http.post(url, body, {headers, timeout})` | A string body is sent as is; an object as JSON. |
| `dlm.storage.get/set/delete/keys` | A small key-value store that survives restarts (256 KiB per plugin). |
| `dlm.plugin` | `{name, version}`. |
| `dlm.config` | The user's settings, defaults filled in (`{}` without any). |
| `dlm.browser.evaluate(url, fn, {waitFor, timeout})` | Run a function on a web page; needs `"browser": true`. |

`dlm.http` answers `{status, headers (lower-case names), body, json()}`. Requests
fail (throw) for hosts outside `net`, for redirects to such hosts, for responses over
8 MiB and after the timeout. There is no file system, no processes, no `require`, no
`fetch` and no timers. The language is ES5.1 with most of ES6; a handler may be
`async` as long as it has finished when it returns, since there is no event loop.

Calls into one plugin never overlap, and each is interrupted when it runs longer than
`timeout`.

### Several files, or a reason why none

A `resolve` that finds more than one file returns them all:

```js
return {
  title: "Holiday photos",
  links: [
    {url: "https://cdn.example.net/1.jpg", name: "1.jpg", size: 120000},
    {url: "https://cdn.example.net/2.m3u8", streamKind: "hls"},
  ],
};
```

Each link takes the same fields as a single result, plus `size` (bytes, only for
display). Links must be absolute, repeats are dropped, and there may be at most
1000. The user picks from the list in `dlm task add` (`--pick 1,3-5` or
`--pick all` without a terminal) or through the API: `POST /v1/resolve` answers
with `links`, and each entry's `source` goes into `POST /v1/tasks` or
`/v1/tasks/batch` as it is. A list of one link behaves like a single `{url}`.

Add `addAll: true` beside `links` to have all of them added without the list:
the CLI then picks all unless `--pick` says otherwise, and API clients see
`addAll` in the lookup and should not ask.

`return {error: "the page has no player"}` shows that text to the user and adds
nothing. An empty `links` does the same. Throwing is different: the plugin is
skipped and dlm downloads the original link.

Creating a task straight from a page with several files fails with
`plugin.multiple_links`; an `{error}` fails with `plugin.resolve_failed`.

## Settings

A plugin declares its settings in the manifest, and dlm stores, checks and
serves them:

```json
"config": {"fields": [
  {"key": "apiKey", "type": "string", "label": "API key", "required": true},
  {"key": "rules", "type": "list", "label": "Rules", "fields": [
    {"key": "enabled", "type": "boolean", "default": true},
    {"key": "patterns", "type": "stringList"},
    {"key": "script", "type": "code"},
    {"key": "timeout", "type": "duration", "default": "30s"}
  ]}
]}
```

| Type | Value |
|---|---|
| `string` | Text up to 2000 bytes. |
| `code` | Text up to 64 KiB. |
| `boolean`, `integer` | `true`/`false`, a whole number. |
| `duration` | Text such as `30s` or `2m`. |
| `stringList` | Up to 200 texts. |
| `list` | Up to 200 objects with the columns in `fields`; a list cannot hold a list. |

A field takes `key`, `type`, `label`, `description`, `required` and `default`.
Read and replace the values with an admin token:

```sh
dlm plugin config get my-plugin           # --schema shows the fields too
dlm plugin config set my-plugin --file values.json    # '-' reads stdin
```

Saving restarts the plugin. The values are kept in a file only the daemon's user
can read (up to 1 MiB), survive `--replace` and are deleted with the plugin.
After an upgrade, values the new schema no longer accepts are left out.

With `matchConfig`, the entries of the named setting are URL patterns. `*` is
any text, but in the host part it cannot reach into the path:
`https://*.example.com/*` matches `en.example.com`, not `example.com` itself
and not `https://other.test/x.example.com/`. A pattern without a scheme covers
`http` and `https`, and a `#fragment` or trailing `/` makes no difference. A
list item whose `enabled` is `false` is ignored; with no patterns the hook
matches nothing. For `refresh`, `start`, `error` and `done` these patterns are
tested against the page the task came from, not against its file link.

## Pages that need a browser

`dlm.http` only fetches. When the links exist only after the page's JavaScript
ran, set `"browser": true` and run a function on the page:

```js
const links = dlm.browser.evaluate(
  ctx.url,
  "async (page) => { await page.waitFor('video'); " +
  "return [...document.querySelectorAll('video source')].map((s) => s.src); }",
  {timeout: 30000},
);
```

The function is a string. It runs in the page, so it sees the page's globals,
receives `{url, waitFor(selector, ms), sleep(ms)}`, may be `async`, and returns
anything JSON can hold (up to 1 MiB). `waitFor` waits for a CSS selector, 10
seconds unless told otherwise. The options' `waitFor` does the same before the
function starts; `timeout` is in milliseconds, 30 seconds by default, and always
ends a second before the plugin's own `timeout`, so raise that in the manifest.

The page opens with the stored cookies of its site, and new cookies are kept.
Downloads and dialogs the page starts are refused. A failure throws an error
whose `code` is `browser.script_failed`, `browser.script_timeout`,
`browser.disabled` (`browserUsage` is `never`), `browser.local_address` (a
browser extension asked for a page of the daemon's own machine) or
`browser.not_a_page` (the address is a file).

## Installing

`dlm plugin install SOURCE` copies a directory (links and `.git` are not copied; at
most 200 files and 5 MiB), or clones an `https://` repository (needs `git`), checks
the manifest, runs the script once and refuses a plugin that registers no handler.
`--replace` upgrades a plugin of the same name and keeps the one that works if the
new one is broken. `dlm plugin rm` deletes the plugin and the data it stored.
