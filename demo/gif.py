#!/usr/bin/env python3
"""Record demo/demo.gif: an agent wipes a project and its database, `oops` brings both back.

Every command runs for real, in a throwaway folder with its own oops data folder.
Needs: oops on PATH (or OOPS_BIN), sqlite3, and `pip install pyte pillow`.

    python3 demo/gif.py [out.gif]
"""
import fcntl
import os
import pty
import select
import shutil
import struct
import subprocess
import sys
import tempfile
import termios

import pyte
from PIL import Image, ImageDraw, ImageFont

COLS, ROWS = 76, 18
FONT_SIZE, SCALE = 15, 2  # drawn at 2x so text stays sharp when GitHub scales it down
PAD, BAR = 18, 30

BG, FG, DIM = (24, 26, 33), (220, 223, 228), (125, 132, 146)
PALETTE = {
    "default": FG, "black": (60, 63, 72), "red": (240, 113, 120), "green": (140, 210, 120),
    "brown": (230, 190, 110), "yellow": (230, 190, 110), "blue": (110, 170, 240),
    "magenta": (200, 140, 230), "cyan": (100, 200, 210), "white": FG,
}

OOPS = os.environ.get("OOPS_BIN") or shutil.which("oops") or "oops"


def font(bold=False):
    name = "DejaVuSansMono-Bold.ttf" if bold else "DejaVuSansMono.ttf"
    for d in ("/usr/share/fonts/truetype/dejavu", "/Library/Fonts", os.path.expanduser("~/Library/Fonts")):
        p = os.path.join(d, name)
        if os.path.exists(p):
            return ImageFont.truetype(p, FONT_SIZE * SCALE)
    sys.exit("DejaVu Sans Mono not found")


REG, BOLD = font(), font(True)
CW = REG.getbbox("M")[2]
CH = int(FONT_SIZE * SCALE * 1.45)


class Recorder:
    def __init__(self, cwd, env):
        self.screen = pyte.Screen(COLS, ROWS)
        self.stream = pyte.Stream(self.screen)
        self.cwd, self.env = cwd, env
        self.frames = []  # (image, milliseconds)

    def feed(self, text):
        self.stream.feed(text.replace("\r\n", "\n").replace("\n", "\r\n"))

    def snap(self, ms, cursor=True):
        self.frames.append((render(self.screen, cursor), ms))

    def type(self, text, prompt="\x1b[1;32m$\x1b[0m ", per_char=38, after=250):
        self.feed(prompt)
        self.snap(350)
        for ch in text:
            self.feed(ch)
            self.snap(per_char)
        self.snap(after)
        self.feed("\n")

    def run(self, cmd, hold=900):
        """Run cmd in a real terminal of the same size and put its output on screen."""
        pid, fd = pty.fork()
        if pid == 0:
            os.chdir(self.cwd)
            os.execvpe("bash", ["bash", "--noprofile", "--norc", "-c", cmd], self.env)
        fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", ROWS, COLS, 0, 0))
        out = b""
        while True:
            r, _, _ = select.select([fd], [], [], 10)
            if not r:
                break
            try:
                chunk = os.read(fd, 4096)
            except OSError:
                break
            if not chunk:
                break
            out += chunk
        os.waitpid(pid, 0)
        self.stream.feed(out.decode("utf-8", "replace"))
        self.snap(hold, cursor=False)

    def say(self, text, color="33", hold=700):
        self.feed(f"\x1b[{color}m{text}\x1b[0m\n")
        self.snap(hold)


def color(fg):
    if fg in PALETTE:
        return PALETTE[fg]
    if fg.startswith("bright"):
        return DIM if fg == "brightblack" else PALETTE.get(fg[6:], FG)
    if len(fg) == 6:
        return tuple(int(fg[i:i + 2], 16) for i in (0, 2, 4))
    return FG


def swatch(size):
    """Every colour the demo uses, drawn as text, so the GIF palette keeps all of them."""
    img = Image.new("RGB", size, BG)
    d = ImageDraw.Draw(img)
    cols = list(PALETTE.values()) + [DIM, (255, 95, 87), (254, 188, 46), (40, 200, 64), (13, 14, 18)]
    for i, c in enumerate(cols):
        d.text((10 + (i % 4) * 200, 10 + (i // 4) * 60), "MW$#ag", fill=c, font=BOLD)
        d.rectangle([150 + (i % 4) * 200, 10 + (i // 4) * 60, 180 + (i % 4) * 200, 40 + (i // 4) * 60], fill=c)
    return img


def render(screen, cursor):
    w, h = COLS * CW + 2 * PAD * SCALE, ROWS * CH + 2 * PAD * SCALE + BAR * SCALE
    img = Image.new("RGB", (w, h), (13, 14, 18))
    d = ImageDraw.Draw(img)
    d.rounded_rectangle([0, 0, w - 1, h - 1], radius=12 * SCALE, fill=BG)
    for i, c in enumerate([(255, 95, 87), (254, 188, 46), (40, 200, 64)]):
        x, y, r = (PAD + 8 + i * 20) * SCALE, (BAR // 2 + 4) * SCALE, 6 * SCALE
        d.ellipse([x - r, y - r, x + r, y + r], fill=c)
    title = "oopsguard demo"
    d.text(((w - BOLD.getlength(title) * 0.8) / 2, 8 * SCALE), title, fill=DIM, font=REG.font_variant(size=int(FONT_SIZE * SCALE * 0.8)))
    top = (BAR + PAD) * SCALE
    for y in range(ROWS):
        line = screen.buffer[y]
        for x in range(COLS):
            ch = line[x]
            if ch.data in (" ", ""):
                continue
            col = color(ch.fg)
            d.text((PAD * SCALE + x * CW, top + y * CH), ch.data, fill=col, font=BOLD if ch.bold else REG)
    if cursor:
        cx, cy = screen.cursor.x, screen.cursor.y
        d.rectangle([PAD * SCALE + cx * CW, top + cy * CH + 4, PAD * SCALE + (cx + 1) * CW - 2, top + (cy + 1) * CH - 6], fill=DIM)
    return img


def main():
    out = os.path.abspath(sys.argv[1] if len(sys.argv) > 1 else os.path.join(os.path.dirname(__file__), "demo.gif"))
    tmp = tempfile.mkdtemp()
    try:
        app = os.path.join(tmp, "app")
        os.makedirs(os.path.join(app, "src"))
        with open(os.path.join(app, "src", "billing.py"), "w") as f:
            f.write("def charge(card, amount):\n    return gateway.pay(card, amount)\n")
        with open(os.path.join(app, ".env"), "w") as f:
            f.write("API_KEY=sk-live-123\n")
        subprocess.run(["sqlite3", "app.db", "create table users(name text); insert into users values ('ada'), ('grace');"], cwd=app, check=True)

        env = dict(os.environ, OOPS_HOME=os.path.join(tmp, ".oops-data"), TERM="xterm-256color",
                   PATH=os.path.dirname(os.path.abspath(OOPS)) + os.pathsep + os.environ["PATH"])
        env.pop("NO_COLOR", None)
        rec = Recorder(app, env)
        rec.snap(500)
        rec.say("# a project: uncommitted code, a .env, a database", color="38;2;125;132;146", hold=500)
        rec.type("ls -A", after=150)
        rec.run("ls -A", hold=500)
        rec.type("sqlite3 app.db 'select * from users'", per_char=22, after=150)
        rec.run("sqlite3 app.db 'select * from users'", hold=900)

        agent_cmd = 'rm -rf src .env && sqlite3 app.db "DROP TABLE users"'
        rec.say("# the agent decides to clean up:", hold=500)
        rec.type(agent_cmd, prompt="\x1b[1;35magent$\x1b[0m ", per_char=24, after=200)
        payload = '{"cwd":"%s","tool_input":{"command":"%s"}}' % (app, agent_cmd.replace('"', '\\"'))
        # What the agent's hook does before the command runs, then the command itself.
        rec.run(f"printf '%s' '{payload}' | oops hook claude 2>&1 | sed 's/^/\\x1b[90m/;s/$/\\x1b[0m/'; {agent_cmd}", hold=700)
        rec.type("ls -A; sqlite3 app.db 'select * from users'", per_char=18, after=150)
        rec.run("ls -A; sqlite3 app.db 'select * from users' 2>&1 | sed 's/^/\\x1b[31m/;s/$/\\x1b[0m/'", hold=1500)

        rec.type("oops", per_char=90, after=300)
        rec.run("oops", hold=1900)
        rec.type("ls -A; sqlite3 app.db 'select * from users'", per_char=18, after=150)
        rec.run("ls -A; sqlite3 app.db 'select * from users'", hold=3200)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)

    frames = [f for f, _ in rec.frames]
    durations = [ms for _, ms in rec.frames]
    w, h = frames[0].size
    frames = [f.resize((w // 2, h // 2), Image.LANCZOS) for f in frames]  # 1x for a small file; text stays crisp from the 2x draw
    sample = Image.new("RGB", (w // 2, h))
    sample.paste(frames[-1], (0, 0))
    sample.paste(swatch((w // 2, h // 2)), (0, h // 2))
    pal = sample.quantize(colors=128, method=Image.Quantize.MEDIANCUT)
    q = [f.quantize(palette=pal, dither=Image.Dither.NONE) for f in frames]
    q[0].save(out, save_all=True, append_images=q[1:], duration=durations, loop=0, optimize=True, disposal=1)
    print(f"{out}: {len(q)} frames, {sum(durations) / 1000:.1f}s, {os.path.getsize(out) // 1024} KB, {w // 2}x{h // 2}")


if __name__ == "__main__":
    main()
