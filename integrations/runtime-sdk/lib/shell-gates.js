// Mandatory Assistant shell gates.
// Match declared command names and script paths.
export function shellWordsRe(words) {
  const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const alts = (Array.isArray(words) ? words : [])
    .filter((w) => typeof w === 'string' && w !== '')
    .map((w) => (w.includes('/') ? `[^\\s;&|()\`"'<>]*${esc(w)}` : `(?:[^\\s;&|()\`"'<>]*/)?${esc(w)}`))
  return alts.length ? new RegExp(`(^|[\\s;&|(\`$"'><])(${alts.join('|')})([\\s;&|)\`"'<>]|$)`) : null
}

const wordSet = (s) => new Set(s.split(' '))
const SHELL_BINARIES = wordSet('sh bash zsh dash ksh ash')
const IDENT_RE = /^[A-Za-z_][A-Za-z0-9_]*$/
const ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/
const PARAM_ZERO_WORD_RE = /^!?(@|[A-Za-z_][A-Za-z0-9_]*\[@\])(?::?\+)?$/
const COPROC_COMPOUND = wordSet('{ if while until')
const CMD_POS_WORDS = wordSet('then do else elif ! {')

const ANSI_C_ESCAPES = { a: '\x07', b: '\b', e: '\x1b', E: '\x1b', f: '\f', n: '\n', r: '\r', t: '\t', v: '\v' }

function makeDelimParts(init = '') {
  return {
    raw: init,
    unq: init,
    bash: init,
    bashUnq: init,
    add(r, u = r, b = r, bu = u) {
      this.raw += r
      this.unq += u
      this.bash += b
      this.bashUnq += bu
    },
    addSub(sub) {
      this.add(sub.raw, sub.unq, sub.bash, sub.bashUnq)
    },
    addDq(dq, locale = false) {
      this.add(dq.text, locale ? `$${dq.unq}` : dq.unq, dq.unq, dq.unq)
    },
    resolve(outerQuoted, delimMode, delimState) {
      const posixDelim = this.unq
      const posixQuoted = outerQuoted || this.unq !== this.raw
      const bashDelim = outerQuoted ? this.bashUnq : this.bash
      if (delimState && (posixDelim !== bashDelim || posixQuoted !== outerQuoted)) {
        delimState.ambiguous = true
      }
      return delimMode === 'bash'
        ? { delim: bashDelim, quoted: outerQuoted }
        : { delim: posixDelim, quoted: posixQuoted }
    },
  }
}

function readRedirOp(s, i) {
  if (s[i] === '<') {
    if (s.startsWith('<<-', i)) return { len: 3, heredoc: true, strip: true }
    if (s.startsWith('<<<', i)) return { len: 3, hereString: true }
    if (s[i + 1] === '<') return { len: 2, heredoc: true, strip: false }
    return { len: (s[i + 1] === '&' || s[i + 1] === '>') ? 2 : 1 }
  }
  return { len: (s[i + 1] === '>' || s[i + 1] === '&' || s[i + 1] === '|') ? 2 : 1 }
}

function skipLineCont(s, i) {
  while (s[i] === '\\' && s[i + 1] === '\n') i += 2
  return i
}

function readSingleQuoted(s, start) {
  let i = start
  while (i < s.length && s[i] !== "'") i++
  return { text: s.slice(start, i), end: i < s.length ? i + 1 : i, closed: i < s.length }
}

function readShortParam(s, start) {
  const ch = s[start]
  if (!ch) return null
  if (/[A-Za-z_]/.test(ch)) {
    let i = start + 1
    let name = ch
    while (i < s.length) {
      i = skipLineCont(s, i)
      if (i < s.length && /[A-Za-z0-9_]/.test(s[i])) name += s[i++]
      else break
    }
    return { raw: `$${name}`, end: i, at: false }
  }
  if (/[0-9@*!-]/.test(ch)) return { raw: `$${ch}`, end: start + 1, at: ch === '@' }
  return null
}

function unescDq(ch, dq) {
  return (ch === '$' || ch === '`' || ch === '\\' || (dq && ch === '"')) ? ch : `\\${ch}`
}

function readAnsiC(command, start) {
  const n = command.length
  let i = start
  let text = ''
  while (i < n && command[i] !== "'") {
    if (command[i] === '\\' && i + 1 < n) {
      const next = command[i + 1]
      const rest = command.slice(i + 2)
      const hex = next === 'x' ? /^[0-9a-fA-F]{1,2}/.exec(rest)
        : next === 'u' ? /^[0-9a-fA-F]{1,4}/.exec(rest)
        : next === 'U' ? /^[0-9a-fA-F]{1,8}/.exec(rest) : null
      if (hex) {
        const cp = parseInt(hex[0], 16)
        if (next === 'x' || cp <= 0x10ffff) text += String.fromCodePoint(cp)
        i += 2 + hex[0].length
        continue
      }
      const oct = /^[0-7]{1,3}/.exec(command.slice(i + 1))
      if (oct) {
        text += String.fromCharCode(parseInt(oct[0], 8))
        i += 1 + oct[0].length
        continue
      }
      text += ANSI_C_ESCAPES[next] ?? next
      i += 2
      continue
    }
    text += command[i++]
  }
  return { text, end: i < n ? i + 1 : i }
}

function consumeHeredocs(command, start, heredocs, embedded, delimMode, delimState) {
  const n = command.length
  let i = start
  for (const hd of heredocs) {
    const bodyStart = i
    let bodyEnd = n
    while (i < n) {
      const nl = command.indexOf('\n', i)
      const lineEnd = nl >= 0 ? nl : n
      let line = command.slice(i, lineEnd)
      if (hd.stripTabs) line = line.replace(/^\t+/, '')
      if (line === hd.delim) {
        bodyEnd = i
        i = nl >= 0 ? nl + 1 : n
        break
      }
      i = nl >= 0 ? nl + 1 : n
    }
    const body = command.slice(bodyStart, bodyEnd)
    if (hd.target) hd.target.push({ text: body, prefixOnly: false })
    if (!hd.quoted && (embedded || hd.target)) {
      const scanned = readDoubleQuoted(body, 0, embedded, delimMode, delimState, false)
      if (hd.target) {
        if (scanned.opRaw.trim() && scanned.opRaw !== body) {
          hd.target.push({ text: scanned.opRaw, prefixOnly: true })
        }
        if (scanned.hasParam && scanned.empty.trim() && scanned.empty !== body && scanned.empty !== scanned.opRaw) {
          hd.target.push({ text: scanned.empty, prefixOnly: true })
        }
      }
    }
  }
  heredocs.length = 0
  return i
}

function readCommandSub(command, start, delimMode, delimState) {
  const n = command.length
  let i = start
  let depth = 1
  let cmdPos = true
  let word = makeDelimParts()
  let hasWord = false
  let wordQuoted = false
  let expectHeredoc = false
  let heredocStrip = false
  const heredocs = []
  const caseStack = []
  const finishWord = () => {
    if (!hasWord) return
    if (expectHeredoc) {
      const resolved = word.resolve(wordQuoted, delimMode, delimState)
      heredocs.push({ delim: resolved.delim, stripTabs: heredocStrip, quoted: resolved.quoted })
      expectHeredoc = false
    } else {
      const top = caseStack.at(-1)
      const inDepth = top?.depth === depth
      const w = word.raw
      if (inDepth && top.stage === 'word') top.stage = 'in'
      else if (inDepth && top.stage === 'in') {
        if (!wordQuoted && w === 'in') top.stage = 'pattern'
      } else if (inDepth && (top.stage === 'pattern' || cmdPos) && !wordQuoted && w === 'esac') {
        caseStack.pop()
        cmdPos = false
      } else if (!inDepth || top.stage === 'body') {
        if (cmdPos && !wordQuoted && w === 'case') caseStack.push({ depth, stage: 'word' })
        cmdPos = !wordQuoted && CMD_POS_WORDS.has(w)
      }
    }
    word = makeDelimParts()
    hasWord = wordQuoted = false
  }
  while (i < n && depth > 0) {
    const ch = command[i]
    if (ch === '#' && !hasWord) {
      while (i < n && command[i] !== '\n') i++
      continue
    }
    if (ch === '\n') {
      finishWord()
      expectHeredoc = false
      cmdPos = true
      i++
      if (heredocs.length) i = consumeHeredocs(command, i, heredocs, null, delimMode, delimState)
      continue
    }
    if (/\s/.test(ch)) {
      finishWord()
      i++
      continue
    }
    if ((ch === '<' || ch === '>') && command[i + 1] !== '(') {
      finishWord()
      const op = readRedirOp(command, i)
      if (op.heredoc) {
        expectHeredoc = true
        heredocStrip = op.strip
      }
      i += op.len
      continue
    }
    if (ch === ';' || ch === '&' || ch === '|') {
      finishWord()
      expectHeredoc = false
      const top = caseStack.at(-1)
      if (ch === ';' && (command[i + 1] === ';' || command[i + 1] === '&')) {
        if (top && top.depth === depth && top.stage === 'body') top.stage = 'pattern'
        i += command.startsWith(';;&', i) ? 3 : 2
      } else {
        i++
      }
      cmdPos = true
      continue
    }
    if (ch === '(') {
      finishWord()
      const top = caseStack.at(-1)
      if (!(top && top.depth === depth && top.stage === 'pattern')) {
        depth++
        cmdPos = true
      }
      i++
      continue
    }
    if (ch === ')') {
      finishWord()
      const top = caseStack.at(-1)
      if (top && top.depth === depth && top.stage === 'pattern') {
        top.stage = 'body'
        cmdPos = true
        i++
        continue
      }
      depth--
      if (depth === 0) return { body: command.slice(start, i), end: i + 1 }
      i++
      continue
    }
    if (ch === '\\' && i + 1 < n) {
      if (command[i + 1] === '\n') {
        i += 2
        continue
      }
      hasWord = wordQuoted = true
      word.add(command[i + 1])
      i += 2
      continue
    }
    if (ch === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === "'") {
        if (delimMode === 'posix') {
          if (delimState) delimState.ambiguous = true
          hasWord = true
          word.add('$')
          i = next
          continue
        }
        hasWord = wordQuoted = true
        const ansi = readAnsiC(command, next + 1)
        word.add(ansi.text)
        i = ansi.end
        continue
      }
      if (command[next] === '(') {
        hasWord = true
        i = readCommandSub(command, next + 1, delimMode, delimState).end
        continue
      }
      if (command[next] === '{') {
        hasWord = true
        const sub = readParamSub(command, next + 1, null, false, delimMode, delimState)
        word.addSub(sub)
        i = sub.end
        continue
      }
      if (command[next] === '"') {
        hasWord = wordQuoted = true
        const dq = readDoubleQuoted(command, next + 1, null, delimMode, delimState)
        word.addDq(dq, true)
        i = dq.end
        continue
      }
    }
    if (ch === "'") {
      hasWord = wordQuoted = true
      const sq = readSingleQuoted(command, i + 1)
      word.add(sq.text)
      i = sq.end
      continue
    }
    if (ch === '"') {
      hasWord = wordQuoted = true
      const dq = readDoubleQuoted(command, i + 1, null, delimMode, delimState)
      word.addDq(dq)
      i = dq.end
      continue
    }
    if (ch === '`') {
      hasWord = true
      i = readBacktick(command, i + 1, false).end
      continue
    }
    hasWord = true
    word.add(ch)
    i++
  }
  return { body: command.slice(start, i), end: i }
}

function readBacktick(command, start, inDoubleQuotes) {
  const n = command.length
  let i = start
  let body = ''
  while (i < n && command[i] !== '`') {
    if (command[i] === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === '\n') {
        i += 2
        continue
      }
      body += unescDq(next, inDoubleQuotes)
      i += 2
      continue
    }
    body += command[i++]
  }
  if (i < n) i++
  return { body, end: i }
}

const PARAM_WORD_OP_END = /^!?(?:[A-Za-z_][A-Za-z0-9_]*(?:\[[^\]\r\n]+\])?|[0-9]+|[*@#?$!-]):?[-=+]$/

function makeExpander() {
  const segs = [{ text: '', raw: '', explicit: false }]
  return {
    segs,
    addText(s, explicit = true, raw = s) {
      const last = segs[segs.length - 1]
      last.text += s
      last.raw += raw
      if (explicit || s.length > 0) last.explicit = true
    },
    addRaw(raw) {
      segs[segs.length - 1].raw += raw
    },
    split() {
      const last = segs[segs.length - 1]
      if (last.explicit) segs.push({ text: '', raw: '', explicit: false })
      else if (segs.length === 1) last.leadingSplit = true
    },
    addSub(subSegs) {
      if (!subSegs || subSegs.length === 0) return
      for (let idx = 0; idx < subSegs.length; idx++) {
        const piece = subSegs[idx]
        if (idx > 0 || piece.leadingSplit) this.split()
        if (piece.explicit || piece.text.length > 0 || piece.raw.length > 0) {
          this.addText(piece.text, piece.explicit, piece.raw)
        }
      }
    },
  }
}

function readParamSub(command, start, embedded, inDoubleQuotes, delimMode, delimState) {
  const n = command.length
  let i = start
  const out = makeDelimParts('${')
  let header = ''
  let headerDead = false
  let bracketDepth = 0
  let opActive = false
  let opText = ''
  let opRaw = ''
  const opExp = inDoubleQuotes ? null : makeExpander()
  const markHdr = () => {
    if (bracketDepth > 0) header += 'x'
    else headerDead = true
  }
  const addOp = (t, r = t) => {
    if (!opActive) return markHdr()
    if (inDoubleQuotes) {
      opText += t
      opRaw += r
    } else {
      opExp.addText(t, true, r)
    }
  }
  while (i < n && command[i] !== '}') {
    const ch = command[i]
    if (ch === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === '\n') {
        i += 2
        continue
      }
      const unqEsc = !inDoubleQuotes ? next : unescDq(next, true)
      out.add(`\\${next}`, unqEsc)
      addOp(unqEsc)
      i += 2
      continue
    }
    if (ch === "'") {
      if (inDoubleQuotes && bracketDepth > 0 && delimMode === 'posix') {
        if (delimState) delimState.ambiguous = true
      } else if (!inDoubleQuotes || (bracketDepth > 0 && delimMode === 'bash')) {
        const sq = readSingleQuoted(command, i + 1)
        const wrapped = `'${sq.text}${sq.closed ? "'" : ''}`
        out.add(wrapped, inDoubleQuotes ? wrapped : sq.text)
        addOp(sq.text)
        i = sq.end
        continue
      }
    }
    if (ch === '"') {
      const dq = readDoubleQuoted(command, i + 1, embedded, delimMode, delimState)
      out.add(`"${dq.text}"`, dq.unq)
      addOp(dq.opText, dq.opRaw)
      i = dq.end
      continue
    }
    if (ch === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        const sub = readCommandSub(command, next + 1, delimMode, delimState)
        embedded?.push(sub.body)
        if (!opActive) markHdr()
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded, inDoubleQuotes, delimMode, delimState)
        out.addSub(sub)
        if (!opActive) markHdr()
        else if (inDoubleQuotes) {
          if (sub.hasOperand) {
            opText += sub.opText
            opRaw += sub.opRaw
          } else opRaw += sub.raw
        } else if (sub.hasOperand) opExp.addSub(sub.opSegs)
        else opExp.addRaw(sub.raw)
        i = sub.end
        continue
      }
      if (!inDoubleQuotes && command[next] === "'") {
        if (delimMode === 'posix') {
          if (delimState) delimState.ambiguous = true
          out.add('$')
          addOp('$')
          i = next
          continue
        }
        const ansi = readAnsiC(command, next + 1)
        out.add(`$'${ansi.text}'`, `'${ansi.text}'`, `'${ansi.text}'`, ansi.text)
        addOp(ansi.text)
        i = ansi.end
        continue
      }
      if (command[next] === '"') {
        const dq = readDoubleQuoted(command, next + 1, embedded, delimMode, delimState)
        out.add(`$"${dq.text}"`, `$${dq.unq}`, `"${dq.text}"`, dq.unq)
        addOp(dq.opText, dq.opRaw)
        i = dq.end
        continue
      }
      const sp = readShortParam(command, next)
      if (sp) {
        out.add(sp.raw)
        if (!opActive) markHdr()
        else if (inDoubleQuotes) opRaw += sp.raw
        else opExp.addRaw(sp.raw)
        i = sp.end
        continue
      }
    }
    if (ch === '`') {
      const sub = readBacktick(command, i + 1, inDoubleQuotes)
      embedded?.push(sub.body)
      if (!opActive) markHdr()
      i = sub.end
      continue
    }
    out.add(ch)
    i++
    if (opActive) {
      if (!inDoubleQuotes && (ch === ' ' || ch === '\t' || ch === '\n')) opExp.split()
      else addOp(ch)
    } else if (!headerDead) {
      if (bracketDepth === 0 && ch === '[' && /^!?[A-Za-z_][A-Za-z0-9_]*$/.test(header)) {
        bracketDepth = 1
        header += '['
      } else if (bracketDepth > 0) {
        if (ch === '[') {
          bracketDepth++
          header += 'x'
        } else if (ch === ']') {
          bracketDepth--
          header += bracketDepth === 0 ? ']' : 'x'
        } else {
          header += (ch === '\n' || ch === '\r') ? 'x' : ch
        }
      } else if (ch === '\n' || ch === '\r' || ch === ' ' || ch === '\t') {
        headerDead = true
      } else {
        header += ch
        if ((ch === '-' || ch === '=' || ch === '+') && PARAM_WORD_OP_END.test(header)) opActive = true
      }
    }
  }
  if (i < n) {
    out.add('}')
    i++
  }
  return Object.assign(out, {
    hasOperand: opActive,
    zeroWord: !headerDead && PARAM_ZERO_WORD_RE.test(header),
    opText,
    opRaw,
    opSegs: opActive && opExp ? opExp.segs : null,
    end: i,
  })
}

function readDoubleQuoted(command, start, embedded, delimMode, delimState, isQuoted = true) {
  const n = command.length
  let i = start
  let text = ''
  let unq = ''
  let empty = ''
  let opText = ''
  let opRaw = ''
  let hasParam = false
  let hasZeroWord = false
  let allZeroWord = true
  const addLit = (s) => {
    allZeroWord = false
    text += s
    unq += s
    empty += s
    opText += s
    opRaw += s
  }
  while (i < n && (!isQuoted || command[i] !== '"')) {
    if (command[i] === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === '\n') {
        i += 2
        continue
      }
      addLit(unescDq(next, isQuoted))
      i += 2
      continue
    }
    if (command[i] === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        allZeroWord = false
        const sub = readCommandSub(command, next + 1, delimMode, delimState)
        embedded?.push(sub.body)
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded, true, delimMode, delimState)
        hasParam = true
        if (sub.zeroWord) hasZeroWord = true
        else allZeroWord = false
        text += sub.raw
        unq += sub.unq
        if (sub.hasOperand) {
          opText += sub.opText
          opRaw += sub.opRaw
        } else {
          opRaw += sub.raw
        }
        i = sub.end
        continue
      }
      const sp = readShortParam(command, next)
      if (sp) {
        hasParam = true
        if (sp.at) hasZeroWord = true
        else allZeroWord = false
        text += sp.raw
        unq += sp.raw
        opRaw += sp.raw
        i = sp.end
        continue
      }
    }
    if (command[i] === '`') {
      allZeroWord = false
      const sub = readBacktick(command, i + 1, isQuoted)
      embedded?.push(sub.body)
      i = sub.end
      continue
    }
    addLit(command[i++])
  }
  if (isQuoted && i < n) i++
  return { text, unq, empty, opText, opRaw, hasParam, zeroWord: hasZeroWord && allZeroWord, end: i }
}

// Parse shell words/operators, split simple commands, and retain nested substitutions.
function tokenizeShell(command, delimMode, delimState) {
  const tokens = []
  const commands = []
  const embedded = []
  const newCmd = () => ({ args: [], skip: [], emptyArgs: [], opArgs: [], opRawArgs: [], opSkip: [], hasParam: false, stdins: [] })
  let cmd = newCmd()
  let cur = makeDelimParts()
  let emptyCur = ''
  let opExp = makeExpander()
  let wordHasParam = false
  let isAssignWord = false
  let hasToken = false
  let quoted = false
  let paramOnly = false
  let redirTarget = false
  let redirWord = false
  let expectHeredoc = false
  let expectHereString = false
  let heredocStrip = false
  let heredocStdin = false
  const heredocs = []
  let i = 0
  const n = command.length
  const endCommand = () => {
    if (cmd.args.length || cmd.stdins.length) {
      commands.push(cmd)
      cmd = newCmd()
    }
  }
  const appendLiteral = (s) => {
    cur.add(s)
    emptyCur += s
    opExp.addText(s, true)
  }
  const appendDoubleQuoted = (dq, locale = false) => {
    if (!hasToken && dq.zeroWord) paramOnly = true
    else if (!dq.zeroWord) paramOnly = false
    hasToken = quoted = true
    if (dq.hasParam) wordHasParam = true
    cur.addDq(dq, locale)
    emptyCur += dq.empty
    opExp.addText(dq.opText, true, dq.opRaw)
  }
  const flush = (asRedir = false) => {
    if (hasToken) {
      if (expectHeredoc) {
        const resolved = cur.resolve(quoted, delimMode, delimState)
        heredocs.push({
          delim: resolved.delim,
          stripTabs: heredocStrip,
          quoted: resolved.quoted,
          target: heredocStdin ? cmd.stdins : null,
        })
        expectHeredoc = heredocStdin = false
      } else if (expectHereString) {
        if (heredocStdin) {
          cmd.stdins.push({ text: cur.raw, prefixOnly: false })
          if (wordHasParam) {
            const opRawText = opExp.segs.filter((s) => s.explicit).map((s) => s.raw).join(' ')
            if (opRawText && opRawText !== cur.raw) cmd.stdins.push({ text: opRawText, prefixOnly: true })
            if (emptyCur && emptyCur !== cur.raw && emptyCur !== opRawText) cmd.stdins.push({ text: emptyCur, prefixOnly: true })
          }
        }
        expectHereString = heredocStdin = false
      }
      tokens.push(cur.raw)
      if (!asRedir && !redirTarget) {
        const vanishable = paramOnly
        const priorAllAssign = cmd.args.every((a) => ASSIGN_RE.test(a))
        cmd.args.push(cur.raw)
        cmd.skip.push(vanishable ? 1 : 0)
        cmd.emptyArgs.push(emptyCur)
        if (wordHasParam) cmd.hasParam = true
        const pushOp = (a, r, s = 0) => {
          cmd.opArgs.push(a)
          cmd.opRawArgs.push(r)
          cmd.opSkip.push(s)
        }
        if (!wordHasParam) {
          pushOp(cur.raw, cur.raw)
        } else {
          const segs = opExp.segs.filter((s) => s.explicit)
          if (isAssignWord && priorAllAssign) {
            pushOp(segs.map((s) => s.text).join(' '), segs.map((s) => s.raw).join(' '))
          } else {
            for (let idx = 0; idx < segs.length; idx++) {
              pushOp(segs[idx].text, segs[idx].raw, vanishable && idx === 0 ? segs.length : 0)
            }
          }
        }
      }
      if (redirTarget) redirTarget = false
      cur = makeDelimParts()
      emptyCur = ''
      opExp = makeExpander()
      wordHasParam = isAssignWord = hasToken = quoted = paramOnly = redirWord = false
    } else if (redirTarget && redirWord) {
      redirTarget = redirWord = expectHereString = heredocStdin = false
    }
  }
  while (i < n) {
    const ch = command[i]
    if (ch === '#' && !hasToken) {
      while (i < n && command[i] !== '\n') i++
      continue
    }
    if ((ch === '<' || ch === '>') && command[i + 1] === '(') {
      const sub = readCommandSub(command, i + 2, delimMode, delimState)
      embedded.push(sub.body)
      hasToken = true
      paramOnly = false
      appendLiteral(`${ch}()`)
      i = sub.end
      continue
    }
    if (ch === '<' || ch === '>') {
      const isFd = hasToken && !quoted && (/^\d+$/.test(cur.raw) || /^\{[A-Za-z_][A-Za-z0-9_]*\}$/.test(cur.raw))
      const stdinFd = !isFd || cur.raw === '0'
      flush(isFd)
      const op = readRedirOp(command, i)
      if (op.heredoc) {
        expectHeredoc = true
        heredocStrip = op.strip
        heredocStdin = stdinFd
      } else if (op.hereString) {
        expectHereString = true
        heredocStdin = stdinFd
      }
      i += op.len
      redirTarget = true
      redirWord = false
      continue
    }
    if (ch === '&' && command[i + 1] === '>') {
      flush()
      i += command[i + 2] === '>' ? 3 : 2
      redirTarget = true
      redirWord = false
      continue
    }
    if (ch === '\n' || /[;|&()]/.test(ch)) {
      flush()
      redirTarget = redirWord = expectHeredoc = expectHereString = heredocStdin = false
      endCommand()
      i++
      if (ch === '\n' && heredocs.length) i = consumeHeredocs(command, i, heredocs, embedded, delimMode, delimState)
      continue
    }
    if (/\s/.test(ch)) {
      flush()
      i++
      continue
    }
    if (ch === '`') {
      const sub = readBacktick(command, i + 1, false)
      embedded.push(sub.body)
      if (redirTarget) redirWord = true
      i = sub.end
      continue
    }
    if (ch === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        const sub = readCommandSub(command, next + 1, delimMode, delimState)
        embedded.push(sub.body)
        if (redirTarget) redirWord = true
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded, false, delimMode, delimState)
        if (!hasToken) paramOnly = true
        hasToken = wordHasParam = true
        cur.addSub(sub)
        if (sub.hasOperand) opExp.addSub(sub.opSegs)
        else opExp.addRaw(sub.raw)
        i = sub.end
        continue
      }
      if (command[next] === "'") {
        if (delimMode === 'posix') {
          if (delimState) delimState.ambiguous = true
          hasToken = true
          paramOnly = false
          appendLiteral('$')
          i = next
          continue
        }
        hasToken = quoted = true
        paramOnly = false
        const ansi = readAnsiC(command, next + 1)
        appendLiteral(ansi.text)
        i = ansi.end
        continue
      }
      if (command[next] === '"') {
        const dq = readDoubleQuoted(command, next + 1, embedded, delimMode, delimState)
        appendDoubleQuoted(dq, true)
        i = dq.end
        continue
      }
      const sp = readShortParam(command, next)
      if (sp) {
        if (!hasToken) paramOnly = true
        hasToken = wordHasParam = true
        cur.add(sp.raw)
        opExp.addRaw(sp.raw)
        i = sp.end
        continue
      }
    }
    if (ch === "'") {
      hasToken = quoted = true
      paramOnly = false
      const sq = readSingleQuoted(command, i + 1)
      appendLiteral(sq.text)
      i = sq.end
      continue
    }
    if (ch === '"') {
      const dq = readDoubleQuoted(command, i + 1, embedded, delimMode, delimState)
      appendDoubleQuoted(dq)
      i = dq.end
      continue
    }
    if (ch === '\\' && i + 1 < n) {
      if (command[i + 1] === '\n') {
        i += 2
        continue
      }
      hasToken = quoted = true
      paramOnly = false
      appendLiteral(command[i + 1])
      i += 2
      continue
    }
    if (ch === '=' && !quoted && !wordHasParam && IDENT_RE.test(cur.raw)) {
      isAssignWord = true
    }
    hasToken = true
    paramOnly = false
    appendLiteral(ch)
    i++
  }
  flush()
  endCommand()
  return { tokens, commands, embedded }
}

function tokenMatchesWord(token, word) {
  if (!token || !word) return false
  const normTok = token.replace(/\\/g, '/')
  const normWord = word.replace(/\\/g, '/')
  if (normTok === normWord) return true
  return normTok.endsWith(`/${normWord}`)
}

function basenameOf(token) {
  const norm = token.replace(/\\/g, '/')
  const idx = norm.lastIndexOf('/')
  return idx >= 0 ? norm.slice(idx + 1) : norm
}

// Build command gates from the current tool inventory.
export function extractShellGates(tools) {
  const out = []
  for (const t of Array.isArray(tools) ? tools : []) {
    if (!Array.isArray(t?.shell) || t.shell.length === 0) continue
    const words = t.shell.filter((w) => typeof w === 'string' && w !== '')
    const re = shellWordsRe(words)
    if (re) out.push({ name: t.name, command: words[0], words, re })
  }
  return out
}

const EXEC_PREFIX = wordSet('env command exec nohup nice time timeout sudo xargs if while until coproc builtin ! { then do else elif')
const PREFIX_ARG_FLAGS = {
  env: wordSet('-u -C -S -P -a --unset --chdir --split-string --argv0 --block-signal --default-signal --ignore-signal'),
  exec: wordSet('-a'),
  nice: wordSet('-n --adjustment'),
  timeout: wordSet('-s -k --signal --kill-after'),
  sudo: wordSet('-u -g -C -h -p -t -r -U -D -R -T --user --group --close-from --host --prompt --type --role --other-user --chdir --chroot --command-timeout'),
  xargs: wordSet('-I -L -n -P -s -E -d -a -R -S -J --arg-file --delimiter --max-args --max-procs --max-chars --process-slot-var'),
}
const XARGS_CLUSTER_ARG_RE = /^-[0tprxov]*[ILnPsEdaRSJ]$/
const ENV_VAR_RE = /^\$\{[A-Za-z_][A-Za-z0-9_]*\}/

function splitEnvString(str) {
  const args = []
  const emptyArgs = []
  let cur = ''
  let emptyCur = ''
  let hasTok = false
  let inDq = false
  const appendBoth = (s) => {
    cur += s
    emptyCur += s
  }
  const flush = () => {
    if (!hasTok) return
    args.push(cur)
    emptyArgs.push(emptyCur)
    cur = emptyCur = ''
    hasTok = false
  }
  for (let i = 0, n = str.length; i < n; ) {
    const ch = str[i]
    if (!inDq && (ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r')) {
      flush()
      i++
      continue
    }
    if (!inDq && ch === '#' && !hasTok) break
    if (!inDq && ch === "'") {
      hasTok = true
      const sq = readSingleQuoted(str, i + 1)
      appendBoth(sq.text)
      i = sq.end
      continue
    }
    if (ch === '"') {
      hasTok = true
      inDq = !inDq
      i++
      continue
    }
    if (ch === '\\' && i + 1 < n) {
      const next = str[i + 1]
      if (next === 'c') {
        flush()
        return { args, emptyArgs }
      }
      if (next === '_') {
        if (inDq) appendBoth(' ')
        else flush()
        i += 2
        continue
      }
      hasTok = true
      appendBoth('fnrtv'.includes(next) ? ANSI_C_ESCAPES[next] : next)
      i += 2
      continue
    }
    if (ch === '$') {
      const m = ENV_VAR_RE.exec(str.slice(i))
      if (m) {
        hasTok = true
        cur += m[0]
        i += m[0].length
        continue
      }
    }
    hasTok = true
    appendBoth(ch)
    i++
  }
  flush()
  return { args, emptyArgs }
}

function envSplitExpansions(cmdArgs, envIdx, vanishSkip, scriptArgs = cmdArgs) {
  if (!isShellPrefix(cmdArgs, envIdx, vanishSkip)) return []
  const build = (argStr, scriptStr, restStart) => {
    const parts = splitEnvString(argStr)
    const scriptParts = argStr === scriptStr ? parts : splitEnvString(scriptStr)
    const aligned = parts.args.length === scriptParts.args.length
    const tailArgs = cmdArgs.slice(restStart)
    const tailScriptArgs = scriptArgs.slice(restStart)
    const tailSkip = vanishSkip ? vanishSkip.slice(restStart) : tailArgs.map(() => 0)
    return {
      args: ['env', ...parts.args, ...tailArgs],
      emptyArgs: ['env', ...parts.emptyArgs, ...tailArgs],
      scriptArgs: ['env', ...(aligned ? scriptParts.args : parts.args), ...tailScriptArgs],
      forceScriptPrefixOnly: !aligned,
      vanishSkip: [0, ...parts.args.map(() => 0), ...tailSkip],
    }
  }
  const collectSplit = (argStart) => {
    const results = []
    for (let m = argStart; m < cmdArgs.length; ) {
      const skip = vanishSkip?.[m] ?? 0
      const entry = build(cmdArgs[m], scriptArgs[m], m + 1)
      if (entry.args.length - (cmdArgs.length - (m + 1)) > 1 || !skip) {
        results.push(entry)
      }
      if (!skip) break
      m += skip
    }
    return results
  }
  for (let j = envIdx + 1; j < cmdArgs.length; j++) {
    const arg = cmdArgs[j]
    if (arg === '--') return []
    if (arg === '-') continue
    if (!arg.startsWith('-')) {
      const skip = vanishSkip?.[j] ?? 0
      if (skip) {
        j += skip - 1
        continue
      }
      return []
    }
    if (arg.startsWith('--')) {
      if (arg.startsWith('--split-string=')) {
        const argStr = arg.slice('--split-string='.length)
        const rawArg = scriptArgs[j]
        const eq = rawArg.indexOf('=')
        return [build(argStr, eq >= 0 ? rawArg.slice(eq + 1) : argStr, j + 1)]
      }
      if (arg === '--split-string') return collectSplit(j + 1)
      if (PREFIX_ARG_FLAGS.env.has(arg)) j++
      continue
    }
    for (let k = 1; k < arg.length; k++) {
      const ch = arg[k]
      if (ch === 'S') {
        if (k + 1 < arg.length) {
          const argStr = arg.slice(k + 1)
          const rawArg = scriptArgs[j]
          const attached = rawArg.startsWith(arg.slice(0, k + 1)) ? rawArg.slice(k + 1) : argStr
          return [build(argStr, attached, j + 1)]
        }
        return collectSplit(j + 1)
      }
      if (PREFIX_ARG_FLAGS.env.has(`-${ch}`)) {
        if (k + 1 === arg.length) j++
        break
      }
    }
  }
  return []
}

function isShellPrefix(args, end, vanishSkip) {
  const nextReal = (pos) => {
    while (pos < end) {
      const s = vanishSkip?.[pos] ?? 0
      if (!s || pos + s >= end) break
      pos += s
    }
    return pos
  }
  for (let k = 0; k < end; k++) {
    const tok = args[k]
    const skip = vanishSkip?.[k] ?? 0
    if (skip && k + skip <= end) {
      k += skip - 1
      continue
    }
    if (ASSIGN_RE.test(tok)) continue
    const w = basenameOf(tok)
    if (!EXEC_PREFIX.has(w)) return false
    const takeArg = PREFIX_ARG_FLAGS[w]
    while (k + 1 < end) {
      const nextSkip = vanishSkip?.[k + 1] ?? 0
      if (args[k + 1].startsWith('-')) {
        const flagPos = ++k
        const flag = args[flagPos]
        const flagSkip = vanishSkip?.[flagPos] ?? 0
        if (flag === '--') break
        if (takeArg?.has(flag) || (w === 'xargs' && XARGS_CLUSTER_ARG_RE.test(flag))) {
          const argPos = nextReal(k + 1)
          if (argPos >= end) {
            if (flagSkip && flagPos + flagSkip <= end) {
              k = flagPos + flagSkip - 1
              continue
            }
            return false
          }
          k = argPos
        } else if (w === 'xargs' && flag === '--max-lines') {
          const argPos = nextReal(k + 1)
          if (argPos < end && /^[0-9]+$/.test(args[argPos])) k = argPos
        }
        continue
      }
      if (nextSkip && k + 1 + nextSkip <= end) {
        k += nextSkip
        continue
      }
      break
    }
    if (w === 'timeout') {
      const durPos = nextReal(k + 1)
      if (durPos >= end) return false
      k = durPos
    } else if (w === 'coproc') {
      const namePos = nextReal(k + 1)
      if (namePos < end && IDENT_RE.test(args[namePos])) {
        const nextPos = nextReal(namePos + 1)
        if (nextPos < end && COPROC_COMPOUND.has(args[nextPos])) k = namePos
      }
    }
  }
  return true
}

function shellCommandArgs(tokens, start, base, vanishSkip, scriptTokens = tokens) {
  const isZsh = base === 'zsh'
  const isKsh = base === 'ksh'
  const shortRe = isZsh ? /^[-+][A-Za-z0-9][A-Za-z0-9_-]*$/ : /^[-+][A-Za-z][A-Za-z0-9_-]*$/
  const out = []
  let readsStdin = false
  const scan = (j, hasC, hasS, mode) => {
    for (; j < tokens.length; j++) {
      const arg = tokens[j]
      if (arg === '+') continue
      if (arg === '--' || arg === '-') {
        if (!hasC && hasS) {
          readsStdin = true
          return
        }
        let allVanish = !hasC
        for (let k = j + 1; k < tokens.length; ) {
          if (hasC || isKsh) out.push(scriptTokens[k])
          const skip = vanishSkip?.[k] ?? 0
          if (!skip) {
            allVanish = false
            break
          }
          k += skip
        }
        if (allVanish) readsStdin = true
        return
      }
      if (arg.startsWith('--') && arg.length > 2) {
        if (arg === '--rcfile' || arg === '--init-file' || (isZsh && arg === '--emulate')) j++
        continue
      }
      if (shortRe.test(arg)) {
        const isDash = arg[0] === '-'
        const pureLetters = /^[-+][A-Za-z]+$/.test(arg)
        if (!isZsh && !isKsh && mode === 'auto') {
          const oIdx = arg.search(/[oO]/)
          if (oIdx > 0 && oIdx < arg.length - 1) {
            if (pureLetters) scan(j, hasC, hasS, 'cluster')
            scan(j, hasC, hasS, 'attached')
            return
          }
        }
        const cluster = !isZsh && !isKsh && mode !== 'attached' && pureLetters
        for (let k = 1; k < arg.length; k++) {
          const ch = arg[k]
          if (ch === 'o' || (!isZsh && !isKsh && ch === 'O')) {
            if (cluster) {
              j++
              continue
            }
            if (k === arg.length - 1) {
              const next = tokens[j + 1]
              if (!isKsh || next === '-' || (next && next[0] !== '-' && next[0] !== '+')) j++
            }
            break
          }
          if (isKsh && ch === 'R') {
            if (k === arg.length - 1) j++
            break
          }
          if (isDash && ch === 'c') hasC = true
          else if (ch === 's') hasS = isDash
        }
        continue
      }
      if (hasC) {
        out.push(scriptTokens[j])
        const skip = vanishSkip?.[j] ?? 0
        if (skip) {
          j += skip - 1
          continue
        }
        return
      }
      const skip = vanishSkip?.[j] ?? 0
      if (skip) {
        if (isKsh && !hasS) out.push(scriptTokens[j])
        j += skip - 1
        continue
      }
      if (hasS) readsStdin = true
      else if (isKsh) out.push(scriptTokens[j])
      return
    }
    if (!hasC) readsStdin = true
  }
  scan(start, false, false, 'auto')
  return { inline: out, readsStdin }
}

function matchTokens(tokens, gates) {
  for (const tok of tokens) {
    for (const g of gates) {
      const words = Array.isArray(g.words) ? g.words : (g.command ? [g.command] : [])
      if (words.some((w) => tokenMatchesWord(tok, w))) return g
    }
  }
  return undefined
}

function matchCommand(cmdArgs, stdins, gates, depth, vanishSkip, prefixOnly = false, scriptArgs = cmdArgs, visited = new Map(), scriptPrefixOnly = false) {
  if (depth > 4) return undefined
  for (let i = 0; i < cmdArgs.length; i++) {
    if (prefixOnly && !isShellPrefix(cmdArgs, i, vanishSkip)) continue
    if (prefixOnly) {
      const direct = matchTokens([cmdArgs[i]], gates)
      if (direct) return direct
    }
    const base = basenameOf(cmdArgs[i])
    if (base === 'eval' && i + 1 < cmdArgs.length) {
      const sub = matchShellGateAt(scriptArgs.slice(i + 1).join(' '), gates, depth + 1, visited, scriptPrefixOnly)
      if (sub) return sub
    } else if (base === 'env') {
      for (const expanded of envSplitExpansions(cmdArgs, i, vanishSkip, scriptArgs)) {
        const nextScriptPrefixOnly = scriptPrefixOnly || expanded.forceScriptPrefixOnly
        if (!prefixOnly) {
          const direct = matchTokens(expanded.args, gates)
          if (direct) return direct
        }
        const tryEnv = (args, pOnly) => {
          const key = JSON.stringify(['E', pOnly ? 1 : 0, nextScriptPrefixOnly ? 1 : 0, args, expanded.scriptArgs, expanded.vanishSkip, stdins])
          const prev = visited.get(key)
          if (prev !== undefined && prev <= depth + 1) return undefined
          visited.set(key, depth + 1)
          return matchCommand(args, stdins, gates, depth + 1, expanded.vanishSkip, pOnly, expanded.scriptArgs, visited, nextScriptPrefixOnly)
        }
        const sub = tryEnv(expanded.args, prefixOnly)
        if (sub) return sub
        if (expanded.emptyArgs.some((a, idx) => a !== expanded.args[idx])) {
          const emptySub = tryEnv(expanded.emptyArgs, true)
          if (emptySub) return emptySub
        }
      }
    } else if (SHELL_BINARIES.has(base)) {
      const { inline, readsStdin } = shellCommandArgs(cmdArgs, i + 1, base, vanishSkip, scriptArgs)
      for (const inner of inline) {
        const sub = matchShellGateAt(inner, gates, depth + 1, visited, scriptPrefixOnly)
        if (sub) return sub
      }
      if (readsStdin && stdins.length && (prefixOnly || isShellPrefix(cmdArgs, i, vanishSkip))) {
        for (const inner of stdins) {
          const sub = matchShellGateAt(inner.text, gates, depth + 1, visited, scriptPrefixOnly || inner.prefixOnly)
          if (sub) return sub
        }
      }
    }
  }
  return undefined
}

function matchShellGatePass(command, gates, depth, delimMode, delimState, visited, prefixOnly) {
  const { tokens, commands, embedded } = tokenizeShell(command, delimMode, delimState)
  if (!prefixOnly) {
    const direct = matchTokens(tokens, gates)
    if (direct) return direct
  }
  // Check eval, env -S, nested shells and substitutions.
  for (const c of commands) {
    const sub = matchCommand(c.args, c.stdins, gates, depth, c.skip, prefixOnly, c.args, visited, prefixOnly)
      || (c.hasParam && (
        matchCommand(c.emptyArgs, c.stdins, gates, depth, c.skip, true, c.args, visited, prefixOnly)
        || matchCommand(c.opArgs, c.stdins, gates, depth, c.opSkip, true, c.opRawArgs, visited, prefixOnly)
      ))
    if (sub) return sub
  }
  for (const inner of embedded) {
    const sub = matchShellGateAt(inner, gates, depth + 1, visited, prefixOnly)
    if (sub) return sub
  }
  return undefined
}

function matchShellGateAt(command, gates, depth, visited, prefixOnly = false) {
  if (depth > 4 || typeof command !== 'string' || !command.trim() || !Array.isArray(gates) || gates.length === 0) {
    return undefined
  }
  const key = `${prefixOnly ? 'P' : 'S'}:${command}`
  const prevDepth = visited.get(key)
  if (prevDepth !== undefined && prevDepth <= depth) return undefined
  visited.set(key, depth)
  const delimState = { ambiguous: false }
  const posixHit = matchShellGatePass(command, gates, depth, 'posix', delimState, visited, prefixOnly)
  if (posixHit) return posixHit
  if (delimState.ambiguous) {
    const bashHit = matchShellGatePass(command, gates, depth, 'bash', null, visited, prefixOnly)
    if (bashHit) return bashHit
  }
  return prefixOnly ? undefined : gates.find((g) => g.re?.test(command))
}

// Find a gate hit, including nested commands.
export function matchShellGate(command, gates, depth = 0) {
  return matchShellGateAt(command, gates, depth, new Map())
}
