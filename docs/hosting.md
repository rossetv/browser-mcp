# Host it

Do the steps in this order: what closes a door comes before what opens one. The examples use `browser.example.com` and
`you@example.com`.

## What you need

- A machine that stays on, amd64 or arm64, with
  [Docker Engine](https://docs.docker.com/engine/install/) 28.0 or later and Compose. The networks use
  [isolated gateway mode](https://docs.docker.com/engine/network/port-publishing/), which
  [28.0.0 added](https://docs.docker.com/engine/release-notes/28/).
- 2 or more CPU cores. The browser may take up to 2 GB of memory, and its nightly update up to 1 GB.
  Where the machine has swap, Docker lets each take as much again from it.
  That holds about 8 heavy tabs. To keep to 8, Claude closes tabs left from earlier tasks, then ones it did nothing
  in, and tells you when one held something filled in or was one you had used. With none to close, it opens no more.
  Tabs you open yourself are not limited.
  Chrome runs only while it is used, and stops about 5 minutes after: the program then takes about 100 MB in all. Claude's
  next call or your page starts it again, signed in as before and with its tabs, but not with what was typed on a page.
  Your page keeps it running while you look at it, and lets go after 5 minutes hidden, or an hour while you have
  control. Chrome stops later, after 20 minutes unused, where Claude did not finish its task, and after an hour where a
  form Claude filled in or a link you have not opened waits for you.
- A domain on Cloudflare, with [Zero Trust](https://developers.cloudflare.com/cloudflare-one/setup/) set up and a way
  to sign in to it. Cloudflare's [one-time PIN](https://developers.cloudflare.com/cloudflare-one/integrations/identity-providers/one-time-pin/)
  by email needs no other account.
- A Claude account with [custom connectors](https://claude.com/docs/connectors/custom/add-unlisted).

## 1. Let only Anthropic reach `/mcp`

`/mcp` is the door Claude uses. In the Cloudflare dashboard, on your domain, add a
[custom rule](https://developers.cloudflare.com/waf/custom-rules/create-dashboard/) with the action **Block** and this
expression:

```text
starts_with(lower(http.host), "browser.example.com") and http.request.uri.path contains "mcp" and not (ip.src in {160.79.104.0/21 153.61.208.0/20})
```

It looks for `mcp` anywhere in the path, as a web server behind Cloudflare may read `/%2Fmcp` as `/mcp` too.

The two ranges are Anthropic's [outbound addresses](https://platform.claude.com/docs/en/api/ip-addresses#outbound-ip-addresses)
on 2026-12-29: compare them with that page. Every Claude user shares them, so this rule comes on top of your sign-in and
does not replace it.

## 2. Lock both doors with Access

In Zero Trust, **Access controls**, **Applications**, make two
[self-hosted applications](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/self-hosted-public-app/)
for your host name. Give each one policy that allows your email address and nothing else.

| | Your page | Claude's door |
|---|---|---|
| Path | none | `mcp` |
| Cookie settings | HttpOnly on, SameSite **Lax** | HttpOnly on |
| Managed OAuth | off | **on** |

The [more specific path wins](https://developers.cloudflare.com/cloudflare-one/access-controls/policies/app-paths/), so
`/mcp` belongs to the second.

On Claude's door, under **Advanced settings**, turn on
[Managed OAuth](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/managed-oauth/)
and add `https://claude.ai/api/mcp/auth_callback` to the allowed redirect URIs,
[Claude's callback](https://claude.com/docs/connectors/building/authentication#callback-urls). The grant session
duration is how long the connector stays signed in.

Leave **Allow localhost clients** and **Allow loopback clients** off: Claude needs neither.

On your page's application:

- **Session duration** is the page's time limit: when it runs out, an open page is disconnected and you sign in again.
- SameSite Lax lets a link you tap in the Claude app find you signed in. Strict would not.

From each application, copy its **Application Audience (AUD) Tag**
([where it is](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/validating-json/)).
Your team domain, such as `example.cloudflareaccess.com`, is under **Zero Trust**, **Settings**.

## 3. Settings

```sh
git clone https://github.com/OWNER/browser-mcp.git
cd browser-mcp/deploy
cp .env.example .env
```

`OWNER` is the account this repository is under, here and in `.env`; in `.env` write it in lower case, as Docker takes
no capital in an image's name. Set the values in `.env`: each is explained [there](../deploy/.env.example). An example
address, team, tag or email left in place stops the program, and its log names it.

Two settings guard your own things, so set them before you start. Set the second whenever the server is at home.

- `BROWSER_MCP_BLOCKED_SITES`: the names of your other apps, not addresses. The browser is kept from their public addresses **only
  where you list them**. The site's own host is always blocked.
- `BROWSER_MCP_BLOCKED_HOMES`: your home's public address, or a name that leads to it. Without it the browser can
  reach whatever your router opens to the internet, and from inside, many routers also answer there with their admin
  page.
  - If your address changes, give a dynamic DNS name; many routers can keep one up to date.
  - If it is fixed, give the address itself: your router's status page shows it, and so does `curl -4 ifconfig.me`, run
    at home. IPv6 needs no entry: the browser never connects over it.

To run your own build instead of the published image, run `docker build -t browser-mcp ..` and set
`BROWSER_MCP_IMAGE=browser-mcp`.

## 4. On Ubuntu and others that restrict user namespaces

Chrome's sandbox needs unprivileged user namespaces inside its container, which
[AppArmor on Ubuntu 23.10 and later restricts](https://chromium.googlesource.com/chromium/src/+/main/docs/security/apparmor-userns-restrictions.md).
There, allow them:

```sh
echo kernel.apparmor_restrict_unprivileged_userns=0 | sudo tee /etc/sysctl.d/60-apparmor-namespace.conf
sudo sysctl --system
```

This lifts that protection for the whole machine. Do not work around
it by turning Chrome's sandbox off.

## 5. Start it

```sh
docker compose up -d
docker compose ps
```

The first start downloads Chrome from Google, over 100 MB. The services are healthy before that ends: Chrome is there
once `docker compose logs updater` says `Chrome updated`, and runs once your page or Claude needs it. The only published
port is `127.0.0.1:8080`, on the machine itself. If 8080 is taken, set `BROWSER_MCP_PORT` in `.env`.

## 6. Open the way in

Make a [Cloudflare Tunnel](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/get-started/create-remote-tunnel/)
and run `cloudflared` on the machine itself (in a container of its own it would not reach that port). Then add a
published application route: your host name, to the service `http://127.0.0.1:8080` (or your `BROWSER_MCP_PORT`).
Adding the route creates the DNS record, so do it only once steps 1 and 2 are saved.

Check both doors:

- Open `https://browser.example.com` in a private window: Cloudflare asks you to sign in, and then your page says
  **Nothing open yet**.
- From your own connection, `curl -i https://browser.example.com/mcp` answers 403 with Cloudflare's block page. A 403
  with nothing in it comes from browser-mcp itself: the request got through, so check steps 1 and 2.

## 7. Add the connector

On [claude.ai](https://claude.ai/customize/connectors) in a browser, choose **Add**, **Add custom connector**, give it
`https://browser.example.com/mcp`, then **Connect** and sign in as yourself. Then use it from the Claude app on your
phone. [Claude's guide](https://claude.com/docs/connectors/custom/add-unlisted) shows the dialog; on a Team or
Enterprise plan an Owner adds it.

## Update

Chrome updates itself every night, when nobody is using the browser. You update the program:

```sh
cd browser-mcp
git pull
cd deploy
docker compose pull
! docker compose ps --status running --services | grep -qx gate || docker compose exec gate /usr/local/bin/browser-mcp idle && docker compose up -d
```

The last line does nothing while the browser is in use, and starts the stack if `gate` is not running. With your own
build, run `docker build -t browser-mcp ..` in place of the pull. Each update leaves the old image on the disk, about
1 GB: `docker image prune` removes every image that no longer has a name.

## Your logins

- **To take a site away from Claude**, sign out on the site itself, from your page.
- The `profile` volume holds your logins, unencrypted, and `data` the sites you added and whether the browser is locked.
  Nothing backs them up. If they are lost, sign in to each site again, by Claude's link or by typing its address on your
  page. The `chrome` volume is downloaded again.
- `docker compose down` stops it and keeps them. `docker compose down -v` deletes them.
- After a restart of the machine, it comes back when Docker does. On a Mac, that is only once someone has logged in.

## Remove it

Remove the connector in Claude, then the tunnel's route, then run `docker compose down -v`. Remove the two Access
applications and the rule last.

Something wrong? [When it breaks](when-it-breaks.md).
