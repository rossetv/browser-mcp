"""Packs the extension under a key that lives only as long as this run, and writes
every file that names the extension's id under the given root."""
import hashlib, io, json, pathlib, struct, subprocess, sys, tempfile, zipfile

source, root = map(pathlib.Path, sys.argv[1:])


def openssl(*args, data=None):
    return subprocess.run(["openssl", *args], input=data, check=True, capture_output=True).stdout


def field(number, data):
    """A length-delimited protobuf field."""
    out = bytearray()
    for n in (number << 3 | 2, len(data)):
        while n > 0x7F:
            out.append(n & 0x7F | 0x80)
            n >>= 7
        out.append(n)
    return bytes(out) + data


def write(path, data):
    target = root / path
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_bytes(data.encode() if isinstance(data, str) else data)


archive = io.BytesIO()
with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as z:
    for path in sorted((source / "extension").iterdir()):
        z.write(path, path.name)
archive = archive.getvalue()

with tempfile.TemporaryDirectory() as directory:
    key = f"{directory}/key"
    openssl("genrsa", "-out", key, "2048")
    public = openssl("rsa", "-in", key, "-pubout", "-outform", "DER")
    digest = hashlib.sha256(public).digest()[:16]
    signed = field(1, digest)
    message = b"CRX3 SignedData\0" + struct.pack("<I", len(signed)) + signed + archive
    signature = openssl("dgst", "-sha256", "-sign", key, data=message)

header = field(2, field(1, public) + field(2, signature)) + field(10000, signed)
extension = digest.hex().translate(str.maketrans("0123456789abcdef", "abcdefghijklmnop"))
crx = "usr/local/lib/browser-mcp/extension.crx"

write(crx, b"Cr24" + struct.pack("<II", 3, len(header)) + header + archive)
write(f"usr/share/google-chrome/extensions/{extension}.json",
      json.dumps({"external_crx": "/" + crx, "external_version": "1.0"}))
write("etc/opt/chrome/native-messaging-hosts/browser_mcp.json", json.dumps({
    "name": "browser_mcp",
    "description": "browser-mcp",
    "path": "/usr/local/lib/browser-mcp/native",
    "type": "stdio",
    "allowed_origins": [f"chrome-extension://{extension}/"],
}))
write("etc/opt/chrome/policies/managed/browser-mcp.json",
      (source / "policies.json").read_text().replace("@ID@", extension))
