# When it breaks

Run `docker compose` commands in `deploy/`. `docker compose ps` shows which service is unhealthy, and
`docker compose logs <service>` why. The logs hold no page address, page text or typing.

## It does not start

| You see | Do this |
|---|---|
| A log names a setting | Fix it in `.env`, then `docker compose up -d` |
| "Chrome is starting" stays, the first time | Chrome is being downloaded; `docker compose logs updater` shows a failure, tried again in an hour |
| "Chrome is starting" stays, any other time, or `browser` is unhealthy and Chrome keeps ending | On Ubuntu and the like, [allow user namespaces](hosting.md#4-on-ubuntu-and-others-that-restrict-user-namespaces) |
| `docker compose up` reports a failed dependency, and `egress` says blocked homes could not be looked up, or gave only a private address | `gate` and `updater` do not start until every name in `BROWSER_MCP_BLOCKED_HOMES` gives a public address. Correct the name. A private answer often comes from a DNS server at home: give the address itself, or set `BROWSER_MCP_RESOLVER` to one that gives the public one. Then `docker compose up -d` |

## Your page

| You see | Do this |
|---|---|
| Refused after the Cloudflare sign-in | See [below](#refused-at-the-door) |
| A link from Claude does not give you control | It is older than an hour, already used or replaced: press **Take control** |
| "Claude still has control. Try again." | Press the button again |
| "In use on your other page." | Press **Take control** here |
| "Chrome has not been updated for a week." | `docker compose logs updater`. If the new Chrome failed its trial, [update the program](hosting.md#update), then `docker compose exec updater rm /chrome/failed && docker compose restart updater` to try it again |
| "Connection lost" | It reconnects by itself; if not, press **Reload**, to sign in to Cloudflare again. Still lost: `docker compose ps` |
| A white page that stays, then Chrome starts again by itself | Chrome had lost every page, as with too many heavy tabs: close those you do not need. Claude is told, and what was filled in may be gone |
| "Chrome is starting" for a second or two, each time you come back | Nothing: Chrome stops while nobody uses it. Your logins and tabs come back, what was typed on a page does not. A form Claude filled in for you stays for an hour |
| "Hold the field and choose Paste" | Your phone did not let the page read the clipboard: paste in the field |

## Claude

| Claude says, or does | Do this |
|---|---|
| The browser is locked | Press **Unlock** on your page |
| You have control | Press **Give back to Claude**; if Claude stopped waiting, write "done" in the chat |
| The browser is busy | Another conversation has it, until it finishes or is idle for 20 minutes; a link it sent and nobody opened holds it for an hour |
| The connector does not connect | Check [Managed OAuth and its redirect URI](hosting.md#2-lock-both-doors-with-access), then Cloudflare's security events: a rule or bot protection may block [Anthropic's addresses](https://platform.claude.com/docs/en/api/ip-addresses), which can change |

## Sites

| You see | Do this |
|---|---|
| Chrome's own page says that the site cannot be reached, is not working or denied access (HTTP ERROR 403) | It is down, or it is your home network, the machine, this site, a listed app, an IPv6-only site, or a port other than 80 and 443: those are meant not to open |
| Every site fails with `ERR_PROXY_CONNECTION_FAILED` | `egress` came back at another address: `docker compose restart browser` |
| A passkey is asked for | Choose a password or a code |
| A site refuses the browser, or shows CAPTCHA after CAPTCHA | Solve it through the link. Some sites may not let this browser in |
| A site signed you out | Sign in again through your page |

## Refused at the door

`docker compose logs gate` says why. It holds no value from the request but, for a wrong host, the `Host` it got:

| `reason=` | Check |
|---|---|
| `wrong host` | `BROWSER_MCP_SITE_URL` is the address you open (the line shows it as `want`, and what arrived as `got`), and no web server in front changes `Host` |
| `not the owner` | `BROWSER_MCP_OWNER` is the email you sign in to Cloudflare with |
| `wrong audience` | The two AUD tags in `.env`: each from its own application, not swapped |
| `wrong issuer` | `BROWSER_MCP_ACCESS_TEAM` |
| `no proof` | The request did not pass Cloudflare Access: check that both applications cover your host name |
| `no key to check its signature with` | `BROWSER_MCP_ACCESS_TEAM`, and that `egress` is healthy |
