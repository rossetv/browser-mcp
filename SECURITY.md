# Security

**Found a problem?** Report it privately: Security tab, "Report a vulnerability". Please do not open a public issue or
pull request. Say how to reproduce it and which commit or image you ran, and leave out your cookies and passwords.

Only the latest image gets fixes.

## The two doors

Both are behind Cloudflare Access, and the program does not trust that alone: on every request it checks Access's signed
proof itself (signature, team, expiry, that it was made for this door, and that the email is the owner's).

| | Your page | `/mcp`, Claude's door |
|---|---|---|
| Cloudflare lets in | you | your sign-in, from Anthropic's addresses only: a rule you set at Cloudflare |
| The program also asks | the site's own name as `Host`; on live connections, its own address as `Origin` | that there is no `Origin` header |
| A proof made for the other door | refused | refused |

Every Claude user shares Anthropic's addresses, so it is the sign-in that keeps others out.

Behind the doors, Chrome reaches the public web only, through a proxy that refuses your home network, the machine and
the addresses you list. While you have control, Claude is cut off from the browser. Claude has no tool that reads
cookies, runs scripts or opens files. The browser's container takes orders from the gatekeeper alone.

## What you accept

- **Your logins lie unencrypted** in the `profile` volume. Whoever runs the machine, or gets a copy of the volume, can
  use them.
- **Cloudflare can see the picture and what you type**, passwords included: both pass through it.
- **Claude acts on what pages say.** Whatever Claude reads anywhere, in a page, or in a mail or file through another
  connector, can steer it: into using your signed-in sites, and into booking or paying. This project adds no
  confirmation step. Claude is told that such text is data, which lowers the risk and does not remove it.
- **Claude may read something that signs you in.** A code or password that a page shows in its text, such as a sign-in
  code in a mail, can be read. Passwords and sign-in codes in a field, and what signs in within an address or a page's
  data, reach it as `[hidden]`. Of a page stopped because you have not added its site, it is told that site's name
  alone, unless it pressed that very link. This is a guard with limits, not a promise: it goes by the names and shapes
  such things usually have.
- **Whoever can use your Claude account** can use every site you signed in to here.

| In scope | Out of scope |
|---|---|
| Getting past either door, or from one to the other | Running it without Cloudflare Access in front |
| Claude seeing or touching the browser while you have control or it is locked | What whoever runs the machine can read |
| Reaching your home network, the machine or a listed app from the browser | Claude being steered by what it reads |
| A tool that gets cookies, runs a script or reads a file | Flaws in Chrome, Cloudflare or Claude themselves |
| Passwords or typed text in a log | |
