"""Stands in for egress: a proxy that serves two made-up sites and refuses all else."""
import ssl, subprocess
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PAGE = b"""<!doctype html><meta charset="utf-8"><title>page</title>
<style>input, button, iframe { position: fixed; left: 20px; width: 300px; height: 40px; border: 1px solid; margin: 0; box-sizing: border-box }</style>
<input style="top: 20px" oninput="location.hash = encodeURIComponent(value)">
<input style="top: 80px" type="password">
<input style="top: 140px" inputmode="numeric" autocomplete="one-time-code">
<button style="top: 200px" onclick="window.open('/popup', '_blank', 'popup,width=400,height=300')">Sign in</button>
<iframe style="top: 260px; height: 80px" src="http://frame.example/"></iframe>
<script>addEventListener('message', e => { location.hash = encodeURIComponent(e.data) })</script>
"""
FRAME = b"""<!doctype html><meta charset="utf-8">
<input style="width: 250px; height: 60px" type="email" oninput="parent.postMessage(value, '*')">
"""
SITES = {
    "http://page.example/": PAGE,
    "http://page.example/popup": b"<!doctype html><title>popup</title>pop-up",
    "http://frame.example/": FRAME,
    "http://page.example/form": b"""<!doctype html><title>form</title>
<form method="post" action="/sent"><button>Send</button></form>
<input type="email" style="position: fixed; left: 20px; top: 80px; width: 300px; height: 40px">""",
    "http://page.example/soon": b"<!doctype html><title>one moment</title><script>location.href = '/popup'</script>",
    "http://page.example/later": b"""<!doctype html><title>one moment</title>
<script>addEventListener('load', () => setTimeout(() => { location.href = '/popup' }, 300))</script>""",
    "http://page.example/framed": b"<!doctype html><title>framed</title><iframe src='http://frame.example/'></iframe>",
}
SENT = b"<!doctype html><title>sent</title>sent"


class Proxy(BaseHTTPRequestHandler):
    posts = 0

    def do_GET(self):
        if self.path == "http://refused.example/":  # as the proxy does
            self.send_response(403)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        body = SITES.get(self.path)
        if self.path == "http://page.example/count":
            body = b"forms sent: %d" % Proxy.posts
        self.send_response(200 if body else 403)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        body = body or b"refused by the stand-in"
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        Proxy.posts += self.path.startswith("http://page.example/sent")  # Chrome sends some of its own
        self.rfile.read(int(self.headers["Content-Length"]))
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(SENT)))
        # So that Chrome may not keep it, as it does not keep what follows a sign-in.
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(SENT)

    def do_CONNECT(self):
        """One site has a certificate that nobody vouches for, and no other is found."""
        if self.path != "untrusted.example:443":
            self.send_error(403)
            return
        self.send_response(200)
        self.end_headers()
        try:
            UNTRUSTED.wrap_socket(self.connection, server_side=True).close()
        except OSError:
            pass  # Chrome hangs up on it
        self.close_connection = True

    def log_message(self, *args):
        pass


subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-noenc", "-days", "2", "-subj", "/CN=untrusted.example",
                "-addext", "subjectAltName=DNS:untrusted.example", "-keyout", "/tmp/key", "-out", "/tmp/certificate"],
               check=True, capture_output=True)
UNTRUSTED = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
UNTRUSTED.load_cert_chain("/tmp/certificate", "/tmp/key")
ThreadingHTTPServer(("0.0.0.0", 3128), Proxy).serve_forever()
