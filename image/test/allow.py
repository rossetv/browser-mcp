"""Lets the test open the two chrome:// pages it reads; everything else stays as shipped."""
import json, pathlib

path = pathlib.Path("/etc/opt/chrome/policies/managed/browser-mcp.json")
policy = json.loads(path.read_text())
policy["URLAllowlist"] += ["chrome://sandbox", "chrome://policy"]
path.write_text(json.dumps(policy))
