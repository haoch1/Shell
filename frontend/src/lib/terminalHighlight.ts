/**
 * Stateful VT100/ANSI-aware terminal syntax highlighter.
 *
 * Highlights plain, uncolored terminal output (shell prompts, IPv4 addresses, URLs,
 * JSON keys, log severity/status keywords, ISO timestamps, file paths, and metrics)
 * using standard 16 ANSI SGR codes so colors automatically harmonize with every
 * light and dark terminal theme.
 *
 * Safety invariants:
 * - Passes alternate-screen apps (`vim`, `htop`, `nano`, `less`, `tmux`) through untouched.
 * - Never overrides text already styled by active SGR sequences (`ls --color`, `git diff`, `bat`).
 * - Cleanly buffers incomplete trailing escape sequences across chunk boundaries.
 * - Fast-paths tiny interactive keystroke echo chunks for zero-latency typing.
 */

const ANSI_RESET = '\x1b[0m';
const ANSI_BOLD = '\x1b[1m';
const ANSI_RED = '\x1b[31m';
const ANSI_GREEN = '\x1b[32m';
const ANSI_YELLOW = '\x1b[33m';
const ANSI_BLUE = '\x1b[34m';
const ANSI_MAGENTA = '\x1b[35m';
const ANSI_CYAN = '\x1b[36m';
const ANSI_MUTED = '\x1b[90m';

const MAX_PENDING_CSI = 256;
const MAX_PENDING_STR = 4096;

// Classic POSIX/Debian/Ubuntu shell prompt at line start: `user@host:path$ `
const PROMPT_STD_RE = /^([a-zA-Z0-9._-]+@[a-zA-Z0-9._-]+)(:)([^\s#$>]+)([#$>])(\s|$)/;
// Bracketed RHEL/CentOS/Rocky/Fedora/Arch prompt at line start: `[user@host path]# `
const PROMPT_BRACKET_RE = /^(\[)([a-zA-Z0-9._-]+@[a-zA-Z0-9._-]+)(\s+)([^\]]+)(\])([#$>])(\s|$)/;

// Single combined non-overlapping regex pass with positional capture groups (avoids per-match named-group object allocs).
const TOKEN_RE = new RegExp(
  [
    // 1. URLs (cyan)
    '(https?:\\/\\/[^\\s"\'<>]+)',
    // 2. JSON object keys (blue)
    '("[^"\\r\\n]{1,48}"(?=\\s*:))',
    // 3. ISO 8601 dates & timestamps (muted gray)
    '(\\b\\d{4}-\\d{2}-\\d{2}(?:[T ]\\d{2}:\\d{2}:\\d{2}(?:\\.\\d+)?(?:Z|[+-]\\d{2}:?\\d{2})?)?\\b)',
    // 4. IPv4 addresses with optional :port or /cidr (magenta)
    '((?<![a-zA-Z0-9_])(?<!\\d\\.)(?:(?:25[0-5]|2[0-4]\\d|1\\d\\d|[1-9]?\\d)\\.){3}(?:25[0-5]|2[0-4]\\d|1\\d\\d|[1-9]?\\d)(?::\\d{1,5}|\\/(?:3[0-2]|[12]?\\d))?(?!\\d)(?!\\.\\d))',
    // 5. Absolute file paths with >= 2 segments (cyan)
    '((?<![a-zA-Z0-9:/._-])\\/(?:[a-zA-Z0-9._-]+\\/)+[a-zA-Z0-9._-]*)',
    // 6. Error / failure keywords (red)
    '(\\b(?:ERROR|FATAL|CRITICAL|PANIC|FAILED|FAIL|Exception|denied|refused)\\b)',
    // 7. Warning keywords (yellow)
    '(\\b(?:WARN|WARNING|DEPRECATED|TIMEOUT)\\b)',
    // 8. Healthy / success status keywords (green)
    '(\\b(?:OK|SUCCESS|SUCCEEDED|ACTIVE|RUNNING|CONNECTED|LISTEN|ENABLED)\\b|\\bUp \\d+(?:\\s+(?:seconds?|minutes?|hours?|days?|weeks?|months?|secs?|mins?|hrs?))?\\b)',
    // 9. Numeric metrics & units (yellow)
    '((?<![\\w.])\\d+(?:\\.\\d+)?(?:%(?![a-zA-Z0-9_])|(?:KiB|MiB|GiB|TiB|kB\\/s|KB\\/s|MB\\/s|GB\\/s|B\\/s|kB|KB|MB|GB|TB|ms|us|ns|s|G|M|K|B)\\b))',
  ].join('|'),
  'g',
);

const GROUP_COLORS = [
  '',
  ANSI_CYAN,    // 1: url
  ANSI_BLUE,    // 2: jsonKey
  ANSI_MUTED,   // 3: isoDate
  ANSI_MAGENTA, // 4: ipv4
  ANSI_CYAN,    // 5: path
  ANSI_RED,     // 6: err
  ANSI_YELLOW,  // 7: warn
  ANSI_GREEN,   // 8: ok
  ANSI_YELLOW,  // 9: metric
] as const;

// Bit flags for non-color SGR styles so partial resets (22/23/24/...) clear accurately.
const STYLE_BOLD_DIM = 1 << 0;
const STYLE_ITALIC = 1 << 1;
const STYLE_UNDERLINE = 1 << 2;
const STYLE_BLINK = 1 << 3;
const STYLE_INVERSE = 1 << 4;
const STYLE_HIDDEN = 1 << 5;
const STYLE_STRIKE = 1 << 6;

function highlightTokens(text: string): string {
  if (!text) return text;
  TOKEN_RE.lastIndex = 0;
  let m = TOKEN_RE.exec(text);
  if (!m) return text;

  let out = '';
  let lastIdx = 0;
  do {
    if (m.index > lastIdx) {
      out += text.slice(lastIdx, m.index);
    }
    let color = '';
    for (let g = 1; g <= 9; g++) {
      if (m[g] !== undefined) {
        color = GROUP_COLORS[g];
        break;
      }
    }
    out += color ? `${color}${m[0]}${ANSI_RESET}` : m[0];
    lastIdx = m.index + m[0].length;
    m = TOKEN_RE.exec(text);
  } while (m !== null);

  if (lastIdx < text.length) {
    out += text.slice(lastIdx);
  }
  return out;
}

function highlightLineSegment(segment: string, atLineStart: boolean): string {
  if (!segment) return segment;
  if (atLineStart) {
    const first = segment.charCodeAt(0);
    if (first === 0x5b) {
      // '[' — only test bracketed prompt regex when '@' is present
      if (segment.indexOf('@') > 1) {
        const brkMatch = PROMPT_BRACKET_RE.exec(segment);
        if (brkMatch) {
          const [full, open, userHost, space, path, close, sigil, trail] = brkMatch;
          const styledPrompt =
            `${open}${ANSI_GREEN}${userHost}${ANSI_RESET}${space}` +
            `${ANSI_CYAN}${path}${ANSI_RESET}${close}${ANSI_BOLD}${sigil}${ANSI_RESET}${trail}`;
          const rest = segment.slice(full.length);
          return rest ? styledPrompt + highlightTokens(rest) : styledPrompt;
        }
      }
    } else if (segment.indexOf('@') > 0) {
      const stdMatch = PROMPT_STD_RE.exec(segment);
      if (stdMatch) {
        const [full, userHost, colon, path, sigil, trail] = stdMatch;
        const styledPrompt =
          `${ANSI_GREEN}${userHost}${ANSI_RESET}${colon}` +
          `${ANSI_CYAN}${path}${ANSI_RESET}${ANSI_BOLD}${sigil}${ANSI_RESET}${trail}`;
        const rest = segment.slice(full.length);
        return rest ? styledPrompt + highlightTokens(rest) : styledPrompt;
      }
    }
  }
  return highlightTokens(segment);
}

function hasVisibleChar(text: string, start: number, end: number): boolean {
  for (let i = start; i < end; i++) {
    if (text.charCodeAt(i) !== 0x07) return true;
  }
  return false;
}

/** Parses an unsigned decimal integer in input[start..end), returning -1 on empty/non-digit. */
function parseUintRange(input: string, start: number, end: number): number {
  if (start >= end) return -1;
  let val = 0;
  for (let p = start; p < end; p++) {
    const d = input.charCodeAt(p) - 0x30;
    if (d < 0 || d > 9) return -1;
    val = val * 10 + d;
  }
  return val;
}

export class TerminalHighlighter {
  private altScreen = false;
  private fgActive = false;
  private bgActive = false;
  private styleMask = 0;
  private atLineStart = true;
  private pendingEsc = '';
  private inRawString: 'osc' | 'st' | null = null;

  private get sgrActive(): boolean {
    return this.fgActive || this.bgActive || this.styleMask !== 0;
  }

  reset(): void {
    this.altScreen = false;
    this.fgActive = false;
    this.bgActive = false;
    this.styleMask = 0;
    this.atLineStart = true;
    this.pendingEsc = '';
    this.inRawString = null;
  }

  /** Flushes any buffered incomplete escape sequence without altering it. */
  flush(): string {
    const tail = this.pendingEsc;
    this.pendingEsc = '';
    return tail;
  }

  process(chunk: string, highlight = true): string {
    if (!chunk) return '';

    // Fast-path tiny interactive keystroke echo for zero-latency typing
    if (
      !this.pendingEsc &&
      !this.inRawString &&
      chunk.length <= 2 &&
      !chunk.includes('\x1b') &&
      !chunk.includes('\n') &&
      !chunk.includes('\r')
    ) {
      if (!this.altScreen && chunk !== '\x07') {
        this.atLineStart = false;
      }
      return chunk;
    }

    const input = this.pendingEsc ? this.pendingEsc + chunk : chunk;
    this.pendingEsc = '';

    // Deferred output builder: stays zero-alloc when input passes through unmodified (altScreen, pre-colored, plain).
    let out = '';
    let hasMutations = false;
    let copiedUpTo = 0;
    let i = 0;

    // Continue pass-through of an oversized OSC / DCS / APC string sequence
    if (this.inRawString !== null) {
      const doneIdx = this.scanRawStringEnd(input, 0, this.inRawString === 'osc');
      if (doneIdx === -1) {
        if (input.endsWith('\x1b')) {
          this.pendingEsc = '\x1b';
          return input.slice(0, -1);
        }
        return input;
      }
      this.inRawString = null;
      i = doneIdx;
    }

    let stopIdx = input.length;

    while (i < input.length) {
      const escIdx = input.indexOf('\x1b', i);
      if (escIdx === -1) {
        const replaced = this.processPlainRange(input, i, input.length, highlight);
        if (replaced !== null) {
          if (!hasMutations) hasMutations = true;
          if (i > copiedUpTo) out += input.slice(copiedUpTo, i);
          out += replaced;
          copiedUpTo = input.length;
        }
        break;
      }
      if (escIdx > i) {
        const replaced = this.processPlainRange(input, i, escIdx, highlight);
        if (replaced !== null) {
          if (!hasMutations) hasMutations = true;
          if (i > copiedUpTo) out += input.slice(copiedUpTo, i);
          out += replaced;
          copiedUpTo = escIdx;
        }
      }

      i = escIdx;
      if (i + 1 >= input.length) {
        this.pendingEsc = '\x1b';
        stopIdx = i;
        break;
      }

      const next = input.charCodeAt(i + 1);

      // CSI: ESC [ <params 0x30..0x3F>* <intermediates 0x20..0x2F>* <final 0x40..0x7E>
      if (next === 0x5b) {
        let j = i + 2;
        while (j < input.length && input.charCodeAt(j) >= 0x30 && input.charCodeAt(j) <= 0x3f) {
          j++;
        }
        const paramEnd = j;
        while (j < input.length && input.charCodeAt(j) >= 0x20 && input.charCodeAt(j) <= 0x2f) {
          j++;
        }
        if (j >= input.length) {
          if (j - i <= MAX_PENDING_CSI) {
            this.pendingEsc = input.slice(i);
            stopIdx = i;
          }
          break;
        }
        const finalCode = input.charCodeAt(j);
        if (finalCode >= 0x40 && finalCode <= 0x7e) {
          this.handleCsiRange(input, i + 2, paramEnd, j > paramEnd, finalCode);
        }
        i = j + 1;
        continue;
      }

      // OSC: ESC ] ... (BEL | ESC \)
      if (next === 0x5d) {
        const endIdx = this.scanRawStringEnd(input, i + 2, true);
        if (endIdx === -1) {
          if (input.length - i > MAX_PENDING_STR) {
            if (input.endsWith('\x1b')) {
              this.pendingEsc = '\x1b';
              stopIdx = input.length - 1;
            }
            this.inRawString = 'osc';
          } else {
            this.pendingEsc = input.slice(i);
            stopIdx = i;
          }
          break;
        }
        i = endIdx;
        continue;
      }

      // DCS (P), SOS (X), PM (^), APC (_): terminated by ST (ESC \)
      if (next === 0x50 || next === 0x58 || next === 0x5e || next === 0x5f) {
        const endIdx = this.scanRawStringEnd(input, i + 2, false);
        if (endIdx === -1) {
          if (input.length - i > MAX_PENDING_STR) {
            if (input.endsWith('\x1b')) {
              this.pendingEsc = '\x1b';
              stopIdx = input.length - 1;
            }
            this.inRawString = 'st';
          } else {
            this.pendingEsc = input.slice(i);
            stopIdx = i;
          }
          break;
        }
        i = endIdx;
        continue;
      }

      // nF ESC sequences with intermediate bytes (e.g. ESC ( B, ESC ) 0, ESC # 8)
      if (next >= 0x20 && next <= 0x2f) {
        let j = i + 1;
        while (j < input.length && input.charCodeAt(j) >= 0x20 && input.charCodeAt(j) <= 0x2f) {
          j++;
        }
        if (j >= input.length) {
          if (j - i <= 16) {
            this.pendingEsc = input.slice(i);
            stopIdx = i;
          }
          break;
        }
        i = j + 1;
        continue;
      }

      // Standard 2-byte ESC sequence (e.g. ESC c, ESC M, ESC =, ESC >)
      if (next >= 0x30 && next <= 0x7e) {
        if (next === 0x63) {
          // RIS: full terminal reset
          this.altScreen = false;
          this.fgActive = false;
          this.bgActive = false;
          this.styleMask = 0;
          this.atLineStart = true;
        }
        i += 2;
        continue;
      }

      // Unexpected control byte after ESC; emit ESC verbatim and continue
      i += 1;
    }

    if (!hasMutations) {
      return stopIdx === input.length ? input : input.slice(0, stopIdx);
    }
    if (copiedUpTo < stopIdx) {
      out += input.slice(copiedUpTo, stopIdx);
    }
    return out;
  }

  private scanRawStringEnd(input: string, start: number, allowBel: boolean): number {
    for (let j = start; j < input.length; j++) {
      const c = input.charCodeAt(j);
      if (allowBel && c === 0x07) {
        return j + 1;
      }
      if (c === 0x1b) {
        if (j + 1 >= input.length) {
          return -1;
        }
        if (input.charCodeAt(j + 1) === 0x5c) {
          return j + 2;
        }
      }
    }
    return -1;
  }

  private handleCsiRange(
    input: string,
    paramStart: number,
    paramEnd: number,
    hasIntermediates: boolean,
    finalCode: number,
  ): void {
    if (hasIntermediates) return;

    // DECSET / DECRST: ESC [ ? <modes> h / l
    if ((finalCode === 0x68 || finalCode === 0x6c) && paramStart < paramEnd && input.charCodeAt(paramStart) === 0x3f) {
      const enable = finalCode === 0x68;
      let p = paramStart + 1;
      while (p <= paramEnd) {
        let sep = p;
        while (sep < paramEnd && input.charCodeAt(sep) !== 0x3b) sep++;
        const mode = parseUintRange(input, p, sep);
        if (mode === 47 || mode === 1047 || mode === 1049) {
          this.altScreen = enable;
        }
        p = sep + 1;
      }
      return;
    }

    // While in alternate-screen TUI mode (vim/htop/tmux), skip SGR & cursor tracking completely.
    if (this.altScreen) return;

    // SGR: ESC [ <params> m
    if (finalCode === 0x6d) {
      if (paramStart === paramEnd) {
        this.resetSgr();
        return;
      }
      // Private SGR prefixes (?, >, <, =) are not standard styling
      const first = input.charCodeAt(paramStart);
      if (first >= 0x3c && first <= 0x3f) return;
      this.applySgrRange(input, paramStart, paramEnd);
      return;
    }

    // Cursor positioning updates line-start tracking for main-screen prompt detection
    if (
      paramStart === paramEnd ||
      (input.charCodeAt(paramStart) >= 0x30 && input.charCodeAt(paramStart) <= 0x3b)
    ) {
      if (finalCode === 0x48 || finalCode === 0x66) {
        // CUP (H) / HVP (f)
        let semi = paramStart;
        while (semi < paramEnd && input.charCodeAt(semi) !== 0x3b) semi++;
        if (semi >= paramEnd) {
          this.atLineStart = true;
        } else {
          const colStart = semi + 1;
          let colEnd = colStart;
          while (colEnd < paramEnd && input.charCodeAt(colEnd) !== 0x3b) colEnd++;
          this.atLineStart = colStart === colEnd || (colEnd - colStart === 1 && input.charCodeAt(colStart) === 0x31);
        }
      } else if (finalCode === 0x47 || finalCode === 0x60) {
        // CHA (G) / HPA (`)
        this.atLineStart =
          paramStart === paramEnd || (paramEnd - paramStart === 1 && input.charCodeAt(paramStart) === 0x31);
      } else if (finalCode === 0x45 || finalCode === 0x46) {
        // CNL (E) / CPL (F)
        this.atLineStart = true;
      } else if (finalCode === 0x43) {
        // CUF (C): cursor forward
        this.atLineStart = false;
      }
    }
  }

  private resetSgr(): void {
    this.fgActive = false;
    this.bgActive = false;
    this.styleMask = 0;
  }

  private applySgrRange(input: string, start: number, end: number): void {
    let p = start;
    while (p <= end) {
      let sep = p;
      let colon = -1;
      while (sep < end) {
        const c = input.charCodeAt(sep);
        if (c === 0x3b) break;
        if (c === 0x3a && colon === -1) colon = sep;
        sep++;
      }

      if (sep === p) {
        this.resetSgr();
        p = sep + 1;
        continue;
      }

      const numEnd = colon === -1 ? sep : colon;
      const code = parseUintRange(input, p, numEnd);
      p = sep + 1;
      if (code < 0) continue;

      if (code === 0) {
        this.resetSgr();
      } else if (code === 1 || code === 2) {
        this.styleMask |= STYLE_BOLD_DIM;
      } else if (code === 3) {
        this.styleMask |= STYLE_ITALIC;
      } else if (code === 4) {
        this.styleMask |= STYLE_UNDERLINE;
      } else if (code === 5 || code === 6) {
        this.styleMask |= STYLE_BLINK;
      } else if (code === 7) {
        this.styleMask |= STYLE_INVERSE;
      } else if (code === 8) {
        this.styleMask |= STYLE_HIDDEN;
      } else if (code === 9) {
        this.styleMask |= STYLE_STRIKE;
      } else if (code === 22) {
        this.styleMask &= ~STYLE_BOLD_DIM;
      } else if (code === 23) {
        this.styleMask &= ~STYLE_ITALIC;
      } else if (code === 24) {
        this.styleMask &= ~STYLE_UNDERLINE;
      } else if (code === 25) {
        this.styleMask &= ~STYLE_BLINK;
      } else if (code === 27) {
        this.styleMask &= ~STYLE_INVERSE;
      } else if (code === 28) {
        this.styleMask &= ~STYLE_HIDDEN;
      } else if (code === 29) {
        this.styleMask &= ~STYLE_STRIKE;
      } else if ((code >= 30 && code <= 37) || (code >= 90 && code <= 97)) {
        this.fgActive = true;
      } else if (code === 39) {
        this.fgActive = false;
      } else if ((code >= 40 && code <= 47) || (code >= 100 && code <= 107)) {
        this.bgActive = true;
      } else if (code === 49) {
        this.bgActive = false;
      } else if (code === 38 || code === 48 || code === 58) {
        if (code === 38) this.fgActive = true;
        else if (code === 48) this.bgActive = true;
        else this.styleMask |= STYLE_UNDERLINE;
        // Skip semicolon-delimited extended color payload so `0` RGB channel isn't treated as reset
        if (colon === -1 && p <= end) {
          let modeSep = p;
          while (modeSep < end && input.charCodeAt(modeSep) !== 0x3b) modeSep++;
          const mode = parseUintRange(input, p, modeSep);
          let skipCount = mode === 5 ? 2 : mode === 2 ? 4 : 0;
          if (skipCount > 0) {
            p = modeSep + 1;
            skipCount--;
            while (skipCount > 0 && p <= end) {
              while (p < end && input.charCodeAt(p) !== 0x3b) p++;
              p++;
              skipCount--;
            }
          }
        }
      }
    }
  }

  /**
   * Processes plain text in input[rangeStart..rangeEnd).
   * Returns null when the range passes through untouched (avoiding copies & string concat).
   */
  private processPlainRange(input: string, rangeStart: number, rangeEnd: number, highlight: boolean): string | null {
    if (rangeStart >= rangeEnd) return null;
    if (this.altScreen) {
      return null;
    }
    if (!highlight || this.sgrActive) {
      this.updateLineStartFromPlainRange(input, rangeStart, rangeEnd);
      return null;
    }
    return this.highlightPlainRange(input, rangeStart, rangeEnd);
  }

  private updateLineStartFromPlainRange(input: string, rangeStart: number, rangeEnd: number): void {
    let lastNl = -1;
    for (let i = rangeEnd - 1; i >= rangeStart; i--) {
      const c = input.charCodeAt(i);
      if (c === 0x0a || c === 0x0d) {
        lastNl = i;
        break;
      }
    }
    if (lastNl === -1) {
      if (hasVisibleChar(input, rangeStart, rangeEnd)) {
        this.atLineStart = false;
      }
      return;
    }
    this.atLineStart = !hasVisibleChar(input, lastNl + 1, rangeEnd);
  }

  private highlightPlainRange(input: string, rangeStart: number, rangeEnd: number): string | null {
    let out = '';
    let modified = false;
    let copiedUpTo = rangeStart;
    let start = rangeStart;

    for (let i = rangeStart; i < rangeEnd; i++) {
      const c = input.charCodeAt(i);
      if (c === 0x0a || c === 0x0d) {
        if (i > start) {
          const seg = input.slice(start, i);
          const hl = highlightLineSegment(seg, this.atLineStart);
          if (hl !== seg) {
            if (!modified) modified = true;
            if (start > copiedUpTo) out += input.slice(copiedUpTo, start);
            out += hl;
            copiedUpTo = i;
          }
        }
        // Preserve exact \r\n, \n, or \r delimiter
        if (c === 0x0d && i + 1 < rangeEnd && input.charCodeAt(i + 1) === 0x0a) {
          i++;
        }
        this.atLineStart = true;
        start = i + 1;
      }
    }

    if (start < rangeEnd) {
      const tail = input.slice(start, rangeEnd);
      const hl = highlightLineSegment(tail, this.atLineStart);
      if (hl !== tail) {
        if (!modified) modified = true;
        if (start > copiedUpTo) out += input.slice(copiedUpTo, start);
        out += hl;
        copiedUpTo = rangeEnd;
      }
      if (hasVisibleChar(input, start, rangeEnd)) {
        this.atLineStart = false;
      }
    }

    if (!modified) return null;
    if (copiedUpTo < rangeEnd) out += input.slice(copiedUpTo, rangeEnd);
    return out;
  }
}
