#!/usr/bin/python3 -I
"""Stands in for `browser-mcp native`: bytes pass between Chrome and hand's socket."""
import os, socket, sys, threading

if sys.argv[1:] != ["native"]:
    sys.exit("only native")

s = socket.socket(socket.AF_UNIX)
s.connect("/run/browser-mcp/native.sock")


def down():
    while data := s.recv(65536):
        os.write(1, data)
    os._exit(0)


threading.Thread(target=down, daemon=True).start()
while data := os.read(0, 65536):
    s.sendall(data)
