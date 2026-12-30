# browser-mcp

<p align="center"><img src="docs/images/how-it-works.svg" alt="Claude on your phone asks for something, and a real Chrome on your server does it. When a site wants a sign-in, Claude sends a link: you sign in on the site's own page from your phone while Claude is cut off, then give the browser back. You can also lock it, and Claude is out until you unlock it. Cloudflare and the server both check that it is you. Websites see an ordinary Chrome at your server's address. The browser reaches the public web only: not your home network, and not your other apps where you list them." width="830"></p>

Claude, in the app on your phone, uses a real Google Chrome on your own server, signed in where you signed in. It is an
MCP server you host yourself, for one owner, behind your own Cloudflare sign-in.

## Use it

Ask in the Claude app, for example "look for places to stay in Lisbon on airbnb.com". When a site wants a sign-in, a
code or a CAPTCHA, Claude sends you a link:

1. Open it. You see the site's own page, live, and Claude can't see or touch the browser.
2. Sign in by touch and keyboard. **Paste** puts a copied code or password in the field; the small arrow at the top
   goes back a page.
3. Press **Give back to Claude**. Claude goes on, signed in.

Your page at the site's own address also lets you watch, take control, sign in to a site ahead of time, and **Lock**
the browser until you unlock it.

Giving back is what lets Claude use a site signed in from then on, and your page names what will be added before you
press: the one Claude says it needs you on (if you take control unasked, the one it was on), or instead the one whose
address you typed last, and the one you leave it on. A sign-in provider such as Google or Apple that a site only leads
you to is not added, unless Claude names it or you type it. Every other site opens in a clean window with none of your
logins. What a page of an added site shows of another site inside it, such as a payment box, Claude can read and press
too, and you may be signed in there. One conversation uses the browser at a time.

## Before you install

- **Claude can book and pay** on a site you are signed in to. It is told to do so only when you ask; this project adds
  no confirmation step, and nothing enforces it.
- **What a page says can steer Claude.** So can anything else it reads. See [what you accept](SECURITY.md#what-you-accept),
  including what Cloudflare and whoever runs the machine can read.
- **Not proven yet:** it runs on an arm64 Mac behind a real Cloudflare, with a real Claude account and phone, but no
  sign-in at Google, Apple or Airbnb has gone through yet, and Airbnb's own security check stayed blank.
  A site may refuse the browser or ask for a CAPTCHA: it has no graphics card, which a site can notice.
- **It does not** store passkeys (sign in another way), solve CAPTCHAs, fake a fingerprint, upload files to a site or
  hand Claude downloads.
- A payment or sign-in that leaves a signed-in site for another, such as PayPal or your bank, stops Claude. You finish
  each one through the link, unless PayPal is added: Claude asked for you at PayPal itself, not at a shop, or you typed it.

## Set it up

You need a machine with Docker (Engine 28.0 or later), 2 or more CPU cores, and a domain on Cloudflare.
[Host it](docs/hosting.md) takes you to the connector in the Claude app.

| To | Read |
|---|---|
| install, update or remove it | [Hosting](docs/hosting.md) |
| fix a problem | [When it breaks](docs/when-it-breaks.md) |
| know what is checked, and report a hole | [Security](SECURITY.md) |
| change the code | [Contributing](CONTRIBUTING.md) |

[GPL-3.0](LICENSE). The page shows the browser with [noVNC](internal/site/static/novnc/LICENSE.txt), under its own
licence. The image also holds TigerVNC's Xvnc (GPL-2.0 or later), built from Debian's source with
[one patch](image/xvnc-mouse.patch); the `xvnc` stage of the [Dockerfile](Dockerfile) fetches that source and builds it.
Not made or endorsed by Anthropic, Google or Cloudflare.
