"""Writes the Teams app's two placeholder icons (standard library only).

Teams needs a 192x192 colour icon and a 32x32 white-on-transparent outline.
Replace them with real artwork when there is some; the sizes must stay.
"""
import struct
import sys
import zlib


def png(path, size, pixel):
    rows = b"".join(b"\x00" + b"".join(pixel(x, y, size) for x in range(size)) for y in range(size))
    def chunk(kind, data):
        body = kind + data
        return struct.pack(">I", len(data)) + body + struct.pack(">I", zlib.crc32(body) & 0xFFFFFFFF)
    header = struct.pack(">IIBBBBB", size, size, 8, 6, 0, 0, 0)  # 8-bit RGBA
    with open(path, "wb") as f:
        f.write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header) + chunk(b"IDAT", zlib.compress(rows, 9)) + chunk(b"IEND", b""))


def mark(x, y, size):
    """A simple "W": two V strokes across the middle of the square."""
    u, v = x / size, y / size
    if not (0.25 <= v <= 0.75):
        return False
    t = (v - 0.25) / 0.5
    stroke = 0.06
    for left, right in ((0.18, 0.5), (0.5, 0.82)):
        mid = (left + right) / 2
        if abs(u - (left + (mid - left) * t)) < stroke or abs(u - (right - (right - mid) * t)) < stroke:
            return True
    return False


def colour(x, y, size):
    return b"\xff\xff\xff\xff" if mark(x, y, size) else b"\x2f\x5b\xea\xff"


def outline(x, y, size):
    return b"\xff\xff\xff\xff" if mark(x, y, size) else b"\x00\x00\x00\x00"


if __name__ == "__main__":
    out = sys.argv[1]
    png(out + "/color.png", 192, colour)
    png(out + "/outline.png", 32, outline)
