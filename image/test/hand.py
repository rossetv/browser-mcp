"""Stands in for hand: starts the screen, openbox and Chrome as hand does, and checks
what the image promises through the extension, the debugging port and real clicks."""
import json, os, pathlib, re, signal, socket, struct, subprocess, time, urllib.request

import websocket

CHROME = ["/chrome/current/opt/google/chrome/chrome", "--remote-debugging-port=9222", "--user-data-dir=/profile/p",
          "--password-store=basic", "--force-device-scale-factor=2", "--no-first-run", "--no-default-browser-check",
          "--hide-crash-restore-bubble", "--disable-gpu"]
SITE = "http://page.example/"


def without_id(field):
    return field and {name: value for name, value in field.items() if name != "id"}


def shape(page):
    return {name: page[name] for name in ("url", "popup", "window")}


def check(what, ok, got=None):
    if not ok:
        raise SystemExit(f"FAIL {what}: {got!r}")
    print("ok  ", what, flush=True)


def until(what, probe, seconds=15):
    end = time.monotonic() + seconds
    while True:
        try:
            if found := probe():
                return found
        except OSError:
            pass
        if time.monotonic() > end:
            raise SystemExit(f"FAIL timed out: {what}")
        time.sleep(0.1)


class Extension:
    def __init__(self, listener):
        self.socket, _ = listener.accept()
        self.data = b""
        self.state = None
        self.states = []
        self.done = {}
        self.orders = 0

    def read(self, wait):
        self.socket.settimeout(wait)
        try:
            chunk = self.socket.recv(65536)
        except TimeoutError:
            return
        if not chunk:
            raise SystemExit("FAIL the extension's connection ended")
        self.data += chunk
        while len(self.data) >= 4:
            end = 4 + struct.unpack("=I", self.data[:4])[0]
            if len(self.data) < end:
                return
            if end > 4 + (1 << 20):
                raise SystemExit(f"FAIL a message longer than hand takes: {end - 4} bytes")
            message, self.data = json.loads(self.data[4:end]), self.data[end:]
            if message["t"] == "state":
                self.state = message
                self.states.append(message)
            else:
                self.done[message["id"]] = message["ok"]

    def wait(self, what, probe, seconds=15):
        end = time.monotonic() + seconds
        while not (self.state and probe(self.state)):
            if time.monotonic() > end:
                raise SystemExit(f"FAIL timed out: {what}: {self.state!r}")
            self.read(0.1)
        print("ok  ", what, flush=True)
        return self.state

    def order(self, t, **more):
        self.orders += 1
        payload = json.dumps({"t": t, "id": self.orders, **more}).encode()
        self.socket.sendall(struct.pack("=I", len(payload)) + payload)
        end = time.monotonic() + 5
        while self.orders not in self.done:
            if time.monotonic() > end:
                raise SystemExit(f"FAIL no answer to {t}")
            self.read(0.1)
        return self.done[self.orders]


class DevTools:
    def __init__(self):
        version = until("the debugging port", lambda: json.load(
            urllib.request.build_opener(urllib.request.ProxyHandler({})).open(
                "http://127.0.0.1:9222/json/version", timeout=2)))
        self.socket = websocket.create_connection(version["webSocketDebuggerUrl"], timeout=10, suppress_origin=True)
        self.calls = 0

    def call(self, method, session=None, **params):
        self.calls += 1
        self.socket.send(json.dumps({"id": self.calls, "method": method, "params": params,
                                     **({"sessionId": session} if session else {})}))
        while True:
            answer = json.loads(self.socket.recv())
            if answer.get("id") == self.calls:
                if "error" in answer:
                    raise SystemExit(f"FAIL {method}: {answer['error']}")
                return answer["result"]

    def evaluate(self, target, expression, **more):
        session = self.call("Target.attachToTarget", targetId=target, flatten=True)["sessionId"]
        value = self.call("Runtime.evaluate", session, expression=expression, returnByValue=True, **more)["result"].get("value")
        self.call("Target.detachFromTarget", sessionId=session)
        return value

    def read(self, url, ready):
        """The text of a new tab at url, shadow trees included, once it holds one of `ready`."""
        target = self.call("Target.createTarget", url=url)["targetId"]
        deep = """(function text(n) { return (n.shadowRoot ? text(n.shadowRoot) : '') +
            Array.from(n.childNodes, c => c.nodeType === 3 ? c.data : /STYLE|SCRIPT/.test(c.nodeName) ? '' : text(c)).join(' ')
            })(document.documentElement)"""

        def probe():
            text = " ".join((self.evaluate(target, deep) or "").split())
            return any(word in text for word in ready) and text

        text = until(f"the text of {url}", probe)
        self.call("Target.closeTarget", targetId=target)
        return text


def click(state, x, y):
    """Clicks at CSS px of the page: the screen is at scale 2 and the page starts below Chrome's bars."""
    subprocess.run(["xdotool", "mousemove", str(2 * x), str(2 * (state["bars"] + y)), "click", "1"], check=True)


def type_over_rfb(text):
    """Types as the gate does: as keys, all at once."""
    with socket.socket(socket.AF_UNIX) as screen:
        screen.connect("/run/x/rfb.sock")
        stream = screen.makefile("rb")
        stream.read(12)
        screen.sendall(b"RFB 003.008\n")
        stream.read(stream.read(1)[0])
        screen.sendall(b"\1")
        stream.read(4)
        screen.sendall(b"\1")
        stream.read(struct.unpack(">20xI", stream.read(24))[0])
        for letter in text:
            screen.sendall(b"".join(struct.pack(">BBxxI", 4, down, ord(letter)) for down in (1, 0)))


def command_lines():
    for path in pathlib.Path("/proc").glob("[0-9]*/cmdline"):
        try:
            words = path.read_bytes().replace(b"\0", b" ").split()
        except OSError:
            continue
        if words and words[0].endswith(b"/chrome"):
            yield words


def filters(kind):
    """How many system call filters each process of Chrome's of this kind is under; the container's is one."""
    found = []
    for path in pathlib.Path("/proc").glob("[0-9]*"):
        try:
            if kind in (path / "cmdline").read_bytes():
                found.append(int(re.search(r"Seccomp_filters:\s+(\d+)", (path / "status").read_text())[1]))
        except OSError:
            continue
    return found


def opens(family, kind):
    try:
        socket.socket(family, kind).close()
        return True
    except PermissionError:
        return False


def main():
    check("sockets are for unix, IPv4 and IPv6 alone",
          all(opens(family, socket.SOCK_STREAM) for family in (socket.AF_UNIX, socket.AF_INET, socket.AF_INET6))
          and not opens(socket.AF_NETLINK, socket.SOCK_RAW) and not opens(socket.AF_NETLINK, socket.SOCK_DGRAM))
    pathlib.Path("/run/x").mkdir()
    pathlib.Path("/run/browser-mcp").mkdir()
    listener = socket.socket(socket.AF_UNIX)
    listener.bind("/run/browser-mcp/native.sock")
    os.chmod("/run/browser-mcp/native.sock", 0o600)
    listener.listen()
    listener.settimeout(30)

    os.environ["DISPLAY"] = ":1"
    log = open("/tmp/log", "wb")
    for command in (["Xvnc", ":1", "-geometry", "1000x1974", "-depth", "24", "-SecurityTypes", "None",
                     "-rfbport", "-1", "-rfbunixpath", "/run/x/rfb.sock"], ["openbox"], CHROME):
        chrome = subprocess.Popen(command, stdout=log, stderr=log)
        if command[0] == "Xvnc":
            until("the screen", lambda: os.path.exists("/run/x/rfb.sock"))
            subprocess.run(["setxkbmap", "eu"], check=True)

    extension = Extension(listener)
    extension.wait("the extension answers", lambda s: True)

    check("open is done", extension.order("open", url=SITE) is True)
    state = extension.wait("the address of the page", lambda s: s["page"] and shape(s["page"]) == {"url": SITE, "popup": False, "window": False})
    check("Chrome's bars are 87 px", state["bars"] == 87, state["bars"])
    check("the first address opened has no page before, not even Chrome's empty one", state["page"]["back"] is False, state["page"])
    check("insert without a field is refused", extension.order("insert", s="x") is False)

    time.sleep(1)  # the page is committed before it is drawn, and only then takes a click
    click(state, 100, 40)
    text = extension.wait("a text field with its rectangle",
                          lambda s: without_id(s["focused"]) == {"kind": "text", "code": False, "x": 20, "y": 20, "w": 300, "h": 40})["focused"]["id"]
    check("insert is done", extension.order("insert", s="é қ") is True)
    state = extension.wait("the field took é қ", lambda s: s["page"] and s["page"]["url"] == SITE + "#%C3%A9%20%D2%9B")
    check("a field typed into keeps its number", state["focused"]["id"] == text, state["focused"])

    click(state, 100, 100)
    password = extension.wait("a password field", lambda s: s["focused"] and s["focused"]["kind"] == "password")["focused"]["id"]
    click(state, 100, 160)
    code = extension.wait("a one-time code", lambda s: s["focused"] and s["focused"]["code"] and s["focused"]["kind"] == "number")["focused"]["id"]
    click(state, 100, 290)
    framed = extension.wait("a field in another site's frame, with no rectangle",
                            lambda s: without_id(s["focused"]) == {"kind": "email", "code": False})["focused"]["id"]
    numbers = [text, password, code, framed]
    check("every field has a number of its own, frames included", len(set(numbers)) == 4, numbers)
    check("insert into the frame is done", extension.order("insert", s="sam@example.com") is True)
    extension.wait("the frame's field took it", lambda s: s["page"] and s["page"]["url"] == SITE + "#sam%40example.com")

    click(state, 100, 220)
    popup = extension.wait("a pop-up", lambda s: s["page"] and shape(s["page"]) == {"url": SITE + "popup", "popup": True, "window": True} and s["bars"] == 35)
    check("no field on the pop-up", popup["focused"] is None, popup["focused"])
    geometry = subprocess.run(["xdotool", "getactivewindow", "getwindowgeometry"], capture_output=True, text=True).stdout
    check("openbox makes the pop-up fill the screen", "Position: 0,0" in geometry and "Geometry: 1000x1974" in geometry, geometry)
    check("close is done", extension.order("close") is True)
    extension.wait("back on the first page",
                   lambda s: s["page"] and s["page"]["url"].startswith(SITE + "#") and not s["page"]["popup"] and s["bars"] == 87)
    check("close of the last page is refused", extension.order("close") is False)

    devtools = DevTools()
    pages = [t for t in devtools.call("Target.getTargets")["targetInfos"] if t["type"] == "page" and t["url"].startswith("http")]
    check("one page is left", len(pages) == 1, pages)
    check("navigator.webdriver is false", devtools.evaluate(pages[0]["targetId"], "navigator.webdriver") is False)
    mouse = devtools.evaluate(pages[0]["targetId"], """['pointer: fine', 'hover: hover', 'any-pointer: fine', 'any-hover: hover',
        'any-pointer: coarse', 'any-hover: none'].filter(query => matchMedia(`(${query})`).matches)""")
    check("a page is told of a mouse, and of no touch screen",
          mouse == ["pointer: fine", "hover: hover", "any-pointer: fine", "any-hover: hover"], mouse)

    accented = "áàäåæçéèëíìïñóòöøßúùüýÿÁÀÄÅÆÇÉÈËÍÌÏÑÓÒÖØÚÙÜÝ£¿¡"  # as in internal/view
    devtools.evaluate(pages[0]["targetId"], """window.unnamed = 0
        addEventListener('keydown', e => { unnamed += !e.code })
        document.querySelector('[type=password]').focus()""")
    type_over_rfb(accented)
    typed = "[document.querySelector('[type=password]').value, unnamed]"
    until("every accented letter", lambda: len(devtools.evaluate(pages[0]["targetId"], typed)[0]) >= len(accented))
    got = devtools.evaluate(pages[0]["targetId"], typed)
    check("accented letters are typed right, each with a key of its own", got == [accented, 0], got)

    def go(url):
        devtools.evaluate(pages[0]["targetId"], f"location.href = {url}")

    go("'#' + 'a'.repeat(1200000)")
    extension.wait("a long address is cut",
                   lambda s: s["page"] and s["page"]["url"].startswith(SITE + "#aaa") and len(s["page"]["url"]) == 4096)
    go("'http://' + 'bank.example.'.repeat(500) + '@page.example/'")
    extension.wait("a long user name is left out, not cut into a host", lambda s: s["page"] and s["page"]["url"] == SITE)
    go("'http://' + 'bank.example.'.repeat(500) + 'other.example/'")
    extension.wait("a host too long to send whole is not sent at all",
                   lambda s: s["page"] and s["page"]["url"] == "http://")

    def shows(what, url, loaded):
        go(f"'{url}'")
        extension.wait(what, lambda s: s["page"] and s["page"]["url"] == url and s["page"]["loaded"] is loaded)

    shows("a page that is there is said to be loaded", SITE, True)
    shows("a certificate nobody vouches for gives a page of Chrome's own", "https://untrusted.example/", False)
    shows("a page again", SITE, True)
    shows("a site that is not found gives a page of Chrome's own", "https://nowhere.example/", False)

    shows("a page once more", SITE, True)
    for url in "http://refused.example/", "http://refused.example/#part":
        shows("an address that the proxy refuses gives a page of Chrome's own", url, False)
        shows("and a page after it", SITE, True)

    def in_front(what, target):
        return extension.wait(what, lambda s: s["page"] and s["page"]["target"] == target)

    def show(target):
        devtools.call("Target.activateTarget", targetId=target)

    go(f"'{SITE}popup'")
    first = pages[0]["targetId"]
    at = SITE + "popup"
    extension.wait("the one page", lambda s: s["page"] and s["page"]["url"] == at)
    second, third = (devtools.call("Target.createTarget", url=at)["targetId"] for _ in range(2))
    for name, target in ("third", third), ("first", first), ("second", second):
        show(target)
        in_front(f"the {name} of three tabs at one address is told from the others", target)
    check("open is done with three tabs at the address", extension.order("open", url=at) is True)
    in_front("open keeps to the tab in front", second)
    other = devtools.call("Target.createTarget", url=SITE)["targetId"]
    in_front("a tab at another address", other)
    page = extension.state["page"]
    check("a tab that no page opened is no second page", shape(page) == {"url": SITE, "popup": False, "window": False}, page)
    check("open is done from another tab", extension.order("open", url=at) is True)
    in_front("open goes back to the tab that was in front last", second)

    def ask(target):
        return extension.order("open", url=at, target=target, site="page.example")

    check("open is done with a tab named", ask(third) is True)
    in_front("open shows the tab named, not the last in front at its address", third)
    check("open is done with a tab that went on", ask(other) is True)
    in_front("a tab that went on within its site is shown", other)
    left = devtools.call("Target.createTarget", url="http://frame.example/")["targetId"]
    in_front("a tab on another site", left)
    check("open is done with a tab that left the site", ask(left) is True)
    in_front("one that left its site is not shown", third)
    devtools.call("Target.closeTarget", targetId=left)
    show(other)
    in_front("another tab again", other)
    check("open is done with a tab that is gone", ask(left) is True)
    in_front("one that is gone is looked for by its address", third)
    show(second)
    in_front("the second again", second)

    def load(address=at, target=None):
        """Orders the address, with a mark on the page there that a new load of it wipes off."""
        devtools.evaluate(target or second, "window.old = true")
        check(f"open is done for {address}", extension.order("open", url=address, **({"target": target, "site": "page.example"} if target else {})) is True)

    def is_new(target):
        return devtools.evaluate(target, "document.readyState === 'complete' && !window.old")

    load()
    until("an address that a tab has is loaded again there", lambda: is_new(second))
    devtools.evaluate(second, "location.hash = 'part'")
    extension.wait("a part of a page", lambda s: s["page"] and s["page"]["url"] == at + "#part")
    load(at + "#part")
    until("and so is a part of a page", lambda: is_new(second))
    in_front("in the same tab", second)
    devtools.evaluate(second, "history.replaceState(null, '', location.pathname)")
    extension.wait("the whole page again", lambda s: s["page"] and s["page"]["url"] == at)
    load(target=second)
    time.sleep(1)  # nothing tells of a load that does not come
    check("the tab named is not loaded again", not is_new(second))

    show(other)
    state = in_front("a page with a field", other)
    time.sleep(1)
    click(state, 100, 100)
    extension.wait("its field", lambda s: s["focused"] and s["focused"]["kind"] == "password")
    check("something is typed there", extension.order("insert", s="half") is True)
    check("open is done for a page with something typed in", extension.order("open", url=SITE) is True)
    added = extension.wait("it is loaded in a tab of its own", lambda s: s["page"] and s["page"]["target"] != other and
                           shape(s["page"]) == {"url": SITE, "popup": False, "window": False})["page"]["target"]
    check("what was typed is still there", devtools.evaluate(other, "document.querySelector('[type=password]').value") == "half")
    devtools.call("Target.closeTarget", targetId=added)
    show(second)
    in_front("the second once more", second)

    before = {t["targetId"] for t in devtools.call("Target.getTargets")["targetInfos"]}
    devtools.evaluate(second, "void open(location.href, '_blank', 'popup,width=400,height=300')", userGesture=True)
    popup = extension.wait("a pop-up at its opener's address",
                           lambda s: s["page"] and s["page"]["url"] == at and s["page"]["target"] not in before)["page"]["target"]
    check("open is done with a pop-up in front", extension.order("open", url=at) is True)
    in_front("open keeps to the pop-up", popup)
    show(second)
    in_front("its opener is told from it", second)

    devtools.evaluate(second, "void open('/', '_blank')", userGesture=True)
    opened = extension.wait("a tab that a page opened is told from a pop-up window", lambda s: s["page"] and
                            shape(s["page"]) == {"url": SITE, "popup": True, "window": False})["page"]["target"]
    devtools.call("Target.closeTarget", targetId=opened)

    devtools.evaluate(third, "void setTimeout(() => { for (;;); })")
    show(third)
    in_front("a tab that hangs is told too", third)
    show(first)
    in_front("and is left again", first)
    for target in second, third, other, popup:
        devtools.call("Target.closeTarget", targetId=target)

    def back_is(what, url, back):
        return extension.wait(what, lambda s: s["page"] and s["page"]["url"] == url and s["page"]["loaded"]
                              and s["page"]["back"] is back)

    def act(target, expression):
        """As a person's press: Chrome's Back passes over what a page does by itself."""
        devtools.evaluate(target, expression, userGesture=True)

    def claudes_tab(url):
        """As Claude makes one: empty, then sent to its address."""
        target = devtools.call("Target.createTarget", url="about:blank")["targetId"]
        time.sleep(1)
        session = devtools.call("Target.attachToTarget", targetId=target, flatten=True)["sessionId"]
        devtools.call("Page.navigate", session, url=url)
        devtools.call("Target.detachFromTarget", sessionId=session)
        return target

    def press(what, url, back):
        check(f"back is done: {what}", extension.order("back") is True)
        return back_is(what, url, back)

    form, sent, popup = SITE + "form", SITE + "sent", SITE + "popup"
    send = "document.forms[0].submit()"

    def post(target="_self", to="/sent"):
        return f"document.body.innerHTML = '<form method=post action={to} target={target}></form>'; {send}"

    tab = claudes_tab(form)
    back_is("the first page of a tab that began empty has none before", form, False)
    check("back with nothing before is refused", extension.order("back") is False)

    act(tab, "location.href = '/popup'")
    back_is("a page reached by a link has one before", popup, True)
    act(tab, "location.href = '/form'")
    back_is("an address been at before, by a link, has pages before", form, True)
    press("to the page between", popup, True)
    press("to the first page, where Back goes off", form, False)

    act(tab, "location.replace('/popup')")
    back_is("a first page put in place of the first has none before", popup, False)
    act(tab, "history.pushState(null, '', '/popup?step')")
    back_is("an address changed without a load has a page before", popup + "?step", True)
    press("to the address before", popup, False)
    act(tab, "history.replaceState(null, '', '/popup?other')")
    back_is("an address replaced after going back is the first still", popup + "?other", False)
    act(tab, "location.hash = 'part'")
    back_is("a part of a page has a page before", popup + "?other#part", True)
    act(tab, "history.back()")
    back_is("the page's own going back counts", popup + "?other", False)

    act(tab, "location.href = '/soon'")
    extension.wait("a script sends the person on", lambda s: s["page"] and s["page"]["url"] == popup)
    press("in one press past the page that sent them on", popup + "?other", False)

    act(tab, "location.href = '/form'")
    back_is("the form", form, True)
    act(tab, send)
    back_is("its answer, which Chrome may not keep", sent, True)
    act(tab, "location.href = '/popup'")
    back_is("the page after the answer", popup, True)
    state = press("past the answer to the form", form, True)
    time.sleep(1)  # as above, drawn a moment after it is committed
    click(state, 100, 100)
    extension.wait("a page come back to says its field again", lambda s: s["focused"] and s["focused"]["kind"] == "email")
    check("and takes what is typed", extension.order("insert", s="sam@example.com") is True)
    check("into that field", devtools.evaluate(tab, "document.querySelector('input').value") == "sam@example.com")
    press("and on to the first page", popup + "?other", False)

    act(tab, "location.href = '/framed'")
    back_is("a page with a frame", SITE + "framed", True)
    press("off it", popup + "?other", False)
    act(tab, "location.href = '/framed'")
    back_is("the page with a frame again", SITE + "framed", True)

    framed = claudes_tab(SITE + "framed")
    back_is("a tab's first page, with a frame", SITE + "framed", False)
    time.sleep(1)
    act(framed, "frames[0].location = 'http://page.example/popup'")
    back_is("history inside a frame counts", SITE + "framed", True)
    check("back is done in the frame", extension.order("back") is True)

    sent_on = claudes_tab(SITE + "later")
    back_is("a first page that sends on later leaves a page to Chrome, though one it passes over", popup, True)
    check("back is done there", extension.order("back") is True)
    back_is("and the empty page under it is turned round from, and then off", popup, False)

    nowhere = claudes_tab("https://nowhere.example/")
    extension.wait("a first page that did not load has none before", lambda s: s["page"] and
                   s["page"]["url"] == "https://nowhere.example/" and not s["page"]["loaded"] and s["page"]["back"] is False)

    act(tab, "void open('/popup', '_blank')")
    second_page = extension.wait("a second page with nothing before", lambda s: s["page"] and s["page"]["popup"] and
                                 s["page"]["url"] == popup and s["page"]["back"] is False)["page"]["target"]
    check("back there is refused", extension.order("back") is False)
    act(second_page, "location.href = '/form'")
    back_is("a second page with a page before", form, True)
    press("within it, to its first page, where Back goes off", popup, False)
    check("and it stays the second page", extension.state["page"]["target"] == second_page)

    def answer_first():
        """A second page whose first page is a form's answer, so that nothing Chrome keeps lies behind."""
        before = {t["targetId"] for t in devtools.call("Target.getTargets")["targetInfos"]}
        act(tab, post("_blank"))
        return extension.wait("a form's answer as a second page", lambda s: s["page"] and
                              s["page"]["url"] == sent and s["page"]["target"] not in before)["page"]["target"]

    stuck = answer_first()
    act(stuck, "location.href = '/popup'")
    back_is("a page after it", popup, True)
    press("with nothing kept behind, on the page left, where Back goes off", popup, False)

    twice = answer_first()
    act(twice, post())
    time.sleep(1)  # the second answer is at the first's address
    back_is("a second answer", sent, True)
    press("with neither kept, at the site's front page", SITE, False)

    for target in framed, sent_on, nowhere, second_page, stuck, twice:
        devtools.call("Target.closeTarget", targetId=target)

    lost = claudes_tab(form)
    back_is("a tab's first page", form, False)
    act(lost, "location.href = 'https://nowhere.example/'")
    extension.wait("a page that did not load has one before", lambda s: s["page"] and
                   s["page"]["url"] == "https://nowhere.example/" and s["page"]["back"] is True)
    press("to the first page, where Back goes off", form, False)

    def gone(what):
        """A form's answer that Chrome did not keep, and what is done about it, if anything, has had its time."""
        extension.wait(what, lambda s: s["page"] and s["page"]["url"] == sent and not s["page"]["loaded"])
        time.sleep(2)
        extension.read(0.1)
        check("and it is left there", extension.state["page"]["url"] == sent, extension.state["page"])

    act(lost, send)
    back_is("a form's answer", sent, True)
    act(lost, "location.href = '/popup'")
    back_is("a page after it", popup, True)
    act(lost, "history.back()")
    gone("gone back to by the page itself, the answer is gone")
    act(lost, "location.href = 'http://page.example/form'")
    back_is("the form again", form, True)
    act(lost, send)
    back_is("a form's answer, where Chrome is then stopped", sent, True)
    sent_before = devtools.read(SITE + "count", ["forms"])
    show(lost)

    def restart():
        nonlocal chrome, extension, devtools
        devtools.call("Browser.close")
        chrome.wait(30)
        chrome = subprocess.Popen(CHROME, stdout=log, stderr=log)
        extension = Extension(listener)
        devtools = DevTools()

    restart()
    extension.wait("brought back, a tab goes from the answer that is gone to the form by itself",
                   lambda s: s["page"] and s["page"]["url"] == form and s["page"]["loaded"])
    sent_after = devtools.read(SITE + "count", ["forms"])
    check("and sends no form again", sent_after == sent_before, (sent_before, sent_after))

    # Two answers in a row, as of a password and then a code.
    lost = claudes_tab(form)
    back_is("the form in another tab", form, False)
    act(lost, post())
    back_is("its answer", sent, True)
    act(lost, post(to="/sent?code"))
    back_is("and the answer to that one's form", sent + "?code", True)
    sent_before = devtools.read(SITE + "count", ["forms"])
    show(lost)
    restart()
    extension.wait("brought back, a tab goes past every answer that is gone",
                   lambda s: s["page"] and s["page"]["url"] == form and s["page"]["loaded"])
    sent_after = devtools.read(SITE + "count", ["forms"])
    check("and sends none of the forms again", sent_after == sent_before, (sent_before, sent_after))

    tab = claudes_tab(form)
    back_is("a form", form, False)
    answer_first()
    restart()
    gone("brought back with nothing behind, the answer is gone")
    check("and Back is off there from the start", not any(s["page"] and s["page"]["url"] == sent and s["page"]["back"]
                                                          for s in extension.states), extension.states)

    def beside_clean_window(what):
        clean = devtools.call("Target.createBrowserContext")["browserContextId"]
        devtools.call("Target.createTarget", url=SITE, browserContextId=clean, newWindow=True)
        extension.wait(what, lambda s: s["page"] is None and s["focused"] is None)
        devtools.call("Target.disposeBrowserContext", browserContextId=clean)
        extension.wait("the page again once it is gone", lambda s: s["page"] is not None)

    beside_clean_window("no page while a clean window is in front")
    worker = next(t for t in devtools.call("Target.getTargets")["targetInfos"] if t["type"] == "service_worker")["targetId"]
    devtools.evaluate(worker, """(ask => {
        let late = false
        chrome.windows.onFocusChanged.addListener(() => { late = true; setTimeout(() => { late = false }, 100) })
        chrome.windows.getLastFocused = async wanted => {
            const window = await ask(wanted)
            return { ...window, focused: window.focused || late }
        }
    })(chrome.windows.getLastFocused)""")
    beside_clean_window("nor when Chrome calls the window behind focused for a moment longer")

    text = devtools.read("http://127.0.0.1:9222/json/version", ["refused", "Browser"])
    check("loopback goes to the proxy too", "refused by the stand-in" in text, text)
    text = devtools.read("file:///etc/passwd", ["This page is blocked", "root:"])
    check("file:///etc/passwd stays closed", "This page is blocked" in text and "root:" not in text, text)
    text = devtools.read("chrome://policy", ["URLBlocklist"])
    shipped = json.loads(pathlib.Path("/etc/opt/chrome/policies/managed/browser-mcp.json").read_text())
    taken = re.findall(r"(\w+) \S+ Platform Machine Mandatory OK ", text)
    check("Chrome took every policy", set(shipped) == set(taken), set(shipped) ^ set(taken))
    # Pages have the models in a secure context alone, and the extension's own files are the only one here.
    target = devtools.call("Target.createTarget", url=f"chrome-extension://{shipped['ExtensionInstallAllowlist'][0]}/manifest.json")["targetId"]
    model = until("an answer about the model", lambda: devtools.evaluate(
        target, """self.isSecureContext && Promise.race([LanguageModel.availability(),
            new Promise(done => setTimeout(done, 5000, 'no answer'))])""", awaitPromise=True))
    check("no page has Chrome fetch a model to run here", model == "unavailable", model)
    devtools.call("Target.closeTarget", targetId=target)
    text = devtools.read("chrome://sandbox", ["sandboxed"])
    check("Chrome's sandbox is on", "You are adequately sandboxed" in text, text)

    lines = list(command_lines())
    weak = [w for line in lines for w in line if w in (b"--no-sandbox", b"--enable-automation")]
    check("no process of Chrome's is unsandboxed or marked automated", lines and not weak, weak)
    for name, kind in ("draws", b"--type=gpu-process"), ("talks to the network", b"utility-sub-type=network."):
        got = filters(kind)
        check(f"the process that {name} has a filter of its own", got and min(got) > 1, got)


signal.signal(signal.SIGALRM, lambda *_: (_ for _ in ()).throw(SystemExit("FAIL the test took too long")))
signal.alarm(180)
try:
    main()
except BaseException:
    if os.path.exists("/tmp/log"):
        print(pathlib.Path("/tmp/log").read_text(errors="replace")[-3000:])
    raise
