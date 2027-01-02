// Mandatory Assistant shell gates.
// Match declared command names and script paths.
export function shellWordsRe(words) {
  const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const alts = (Array.isArray(words) ? words : [])
    .filter((w) => typeof w === 'string' && w !== '')
    .map((w) => (w.includes('/') ? `[^\\s;&|()\`"'<>]*${esc(w)}` : `(?:[^\\s;&|()\`"'<>]*/)?${esc(w)}`))
  return alts.length ? new RegExp(`(^|[\\s;&|(\`$"'><])(${alts.join('|')})([\\s;&|)\`"'<>]|$)`) : null
}

const SHELL_BINARIES = new Set(['sh', 'bash', 'zsh', 'dash', 'ksh', 'ash'])

const ANSI_C_ESCAPES = { a: '\x07', b: '\b', e: '\x1b', E: '\x1b', f: '\f', n: '\n', r: '\r', t: '\t', v: '\v', '\\': '\\', "'": "'", '"': '"', '?': '?' }

function skipLineCont(s, i) {
  while (s[i] === '\\' && s[i + 1] === '\n') i += 2
  return i
}

function readAnsiC(command, start) {
  const n = command.length
  let i = start
  let text = ''
  while (i < n && command[i] !== "'") {
    if (command[i] === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === 'x') {
        const hex = /^[0-9a-fA-F]{1,2}/.exec(command.slice(i + 2))
        if (hex) {
          text += String.fromCharCode(parseInt(hex[0], 16))
          i += 2 + hex[0].length
          continue
        }
      }
      const oct = /^[0-7]{1,3}/.exec(command.slice(i + 1))
      if (oct) {
        text += String.fromCharCode(parseInt(oct[0], 8))
        i += 1 + oct[0].length
        continue
      }
      if (next === 'u' || next === 'U') {
        const uni = (next === 'u' ? /^[0-9a-fA-F]{1,4}/ : /^[0-9a-fA-F]{1,8}/).exec(command.slice(i + 2))
        if (uni) {
          const cp = parseInt(uni[0], 16)
          if (cp <= 0x10ffff) text += String.fromCodePoint(cp)
          i += 2 + uni[0].length
          continue
        }
      }
      text += ANSI_C_ESCAPES[next] ?? next
      i += 2
      continue
    }
    text += command[i++]
  }
  if (i < n) i++
  return { text, end: i }
}

function scanHeredocBody(body, embedded, delimMode = 'posix', delimState = null) {
  const n = body.length
  let i = 0
  let operandBody = ''
  let emptyBody = ''
  let hasParam = false
  while (i < n) {
    if (body[i] === '\\' && i + 1 < n) {
      const next = body[i + 1]
      if (next === '\n') {
        i += 2
        continue
      }
      const esc = (next === '$' || next === '`' || next === '\\') ? next : `\\${next}`
      operandBody += esc
      emptyBody += esc
      i += 2
      continue
    }
    if (body[i] === '$') {
      const next = skipLineCont(body, i + 1)
      if (body[next] === '(') {
        const sub = readCommandSub(body, next + 1, delimMode, delimState)
        embedded?.push(sub.body)
        i = sub.end
        continue
      }
      if (body[next] === '{') {
        const sub = readParamSub(body, next + 1, embedded, true, delimMode, delimState)
        hasParam = true
        if (sub.hasOperand) operandBody += sub.operandRawText
        else operandBody += sub.text
        i = sub.end
        continue
      }
    }
    if (body[i] === '`') {
      const sub = readBacktick(body, i + 1, false)
      embedded?.push(sub.body)
      i = sub.end
      continue
    }
    const ch = body[i++]
    operandBody += ch
    emptyBody += ch
  }
  return { hasParam, operandBody, emptyBody }
}

function resolveHeredocDelim(cur, curUnq, curBash, curBashUnq, outerQuoted, delimMode, delimState) {
  const posixDelim = curUnq
  const posixQuoted = outerQuoted || curUnq !== cur
  const bashDelim = outerQuoted ? curBashUnq : curBash
  const bashQuoted = outerQuoted
  if (delimState && (posixDelim !== bashDelim || posixQuoted !== bashQuoted)) {
    delimState.ambiguous = true
  }
  return delimMode === 'bash'
    ? { delim: bashDelim, quoted: bashQuoted }
    : { delim: posixDelim, quoted: posixQuoted }
}

function consumeHeredocs(command, start, heredocs, embedded, delimMode = 'posix', delimState = null) {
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
      const scanned = scanHeredocBody(body, embedded, delimMode, delimState)
      if (hd.target) {
        if (scanned.operandBody.trim() && scanned.operandBody !== body) {
          hd.target.push({ text: scanned.operandBody, prefixOnly: false })
        }
        if (scanned.hasParam && scanned.emptyBody.trim() && scanned.emptyBody !== body && scanned.emptyBody !== scanned.operandBody) {
          hd.target.push({ text: scanned.emptyBody, prefixOnly: true })
        }
      }
    }
  }
  heredocs.length = 0
  return i
}

function readCommandSub(command, start, delimMode = 'posix', delimState = null) {
  const n = command.length
  let i = start
  let depth = 1
  let cmdPos = true
  let word = ''
  let wordUnq = ''
  let wordBash = ''
  let wordBashUnq = ''
  let hasWord = false
  let wordQuoted = false
  let expectHeredoc = false
  let heredocStrip = false
  const heredocs = []
  const caseStack = []
  const appendWord = (s) => {
    word += s
    wordUnq += s
    wordBash += s
    wordBashUnq += s
  }
  const finishWord = () => {
    if (!hasWord) return
    if (expectHeredoc) {
      const resolved = resolveHeredocDelim(word, wordUnq, wordBash, wordBashUnq, wordQuoted, delimMode, delimState)
      heredocs.push({ delim: resolved.delim, stripTabs: heredocStrip, quoted: resolved.quoted })
      expectHeredoc = false
    } else {
      const top = caseStack.at(-1)
      if (top && top.depth === depth) {
        if (top.stage === 'word') {
          top.stage = 'in'
        } else if (top.stage === 'in' && !wordQuoted && word === 'in') {
          top.stage = 'pattern'
        } else if ((top.stage === 'pattern' || (top.stage === 'body' && cmdPos)) && !wordQuoted && word === 'esac') {
          caseStack.pop()
          cmdPos = false
        } else if (top.stage === 'body') {
          if (cmdPos && !wordQuoted && word === 'case') caseStack.push({ depth, stage: 'word' })
          cmdPos = !wordQuoted && (word === 'then' || word === 'do' || word === 'else' || word === 'elif' || word === '!' || word === '{')
        }
      } else {
        if (cmdPos && !wordQuoted && word === 'case') caseStack.push({ depth, stage: 'word' })
        cmdPos = !wordQuoted && (word === 'then' || word === 'do' || word === 'else' || word === 'elif' || word === '!' || word === '{')
      }
    }
    word = ''
    wordUnq = ''
    wordBash = ''
    wordBashUnq = ''
    hasWord = false
    wordQuoted = false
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
    if (ch === '<' && command[i + 1] !== '(') {
      finishWord()
      if (command.startsWith('<<-', i)) {
        expectHeredoc = true
        heredocStrip = true
        i += 3
      } else if (command.startsWith('<<<', i)) {
        i += 3
      } else if (command[i + 1] === '<') {
        expectHeredoc = true
        heredocStrip = false
        i += 2
      } else {
        i += (command[i + 1] === '&' || command[i + 1] === '>') ? 2 : 1
      }
      continue
    }
    if (ch === '>' && command[i + 1] !== '(') {
      finishWord()
      i += (command[i + 1] === '>' || command[i + 1] === '&' || command[i + 1] === '|') ? 2 : 1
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
      hasWord = true
      wordQuoted = true
      appendWord(command[i + 1])
      i += 2
      continue
    }
    if (ch === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === "'") {
        if (delimMode === 'posix') {
          if (delimState) delimState.ambiguous = true
          hasWord = true
          appendWord('$')
          i = next
          continue
        }
        hasWord = true
        wordQuoted = true
        const ansi = readAnsiC(command, next + 1)
        appendWord(ansi.text)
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
        word += sub.text
        wordUnq += sub.unquotedText
        wordBash += sub.bashText
        wordBashUnq += sub.bashUnqText
        i = sub.end
        continue
      }
      if (command[next] === '"') {
        hasWord = true
        wordQuoted = true
        const dq = readDoubleQuoted(command, next + 1, null, delimMode, delimState)
        word += dq.text
        wordUnq += `$${dq.unquotedText}`
        wordBash += dq.unquotedText
        wordBashUnq += dq.unquotedText
        i = dq.end
        continue
      }
    }
    if (ch === "'") {
      hasWord = true
      wordQuoted = true
      i++
      let sq = ''
      while (i < n && command[i] !== "'") sq += command[i++]
      appendWord(sq)
      if (i < n) i++
      continue
    }
    if (ch === '"') {
      hasWord = true
      wordQuoted = true
      const dq = readDoubleQuoted(command, i + 1, null, delimMode, delimState)
      word += dq.text
      wordUnq += dq.unquotedText
      wordBash += dq.unquotedText
      wordBashUnq += dq.unquotedText
      i = dq.end
      continue
    }
    if (ch === '`') {
      hasWord = true
      i++
      while (i < n && command[i] !== '`') i += command[i] === '\\' && i + 1 < n ? 2 : 1
      if (i < n) i++
      continue
    }
    hasWord = true
    appendWord(ch)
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
      body += (next === '$' || next === '`' || next === '\\' || (inDoubleQuotes && next === '"')) ? next : `\\${next}`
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

function readParamSub(command, start, embedded, inDoubleQuotes = true, delimMode = 'posix', delimState = null) {
  const n = command.length
  let i = start
  let text = '${'
  let unquotedText = '${'
  let bashText = '${'
  let bashUnqText = '${'
  let header = ''
  let headerDead = false
  let bracketDepth = 0
  let opActive = false
  let operandText = ''
  let operandRawText = ''
  const opExp = inDoubleQuotes ? null : makeExpander()
  while (i < n && command[i] !== '}') {
    const ch = command[i]
    if (ch === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === '\n') {
        i += 2
        continue
      }
      const rawEsc = `\\${next}`
      const unqEsc = !inDoubleQuotes
        ? next
        : ((next === '"' || next === '\\' || next === '$' || next === '`') ? next : rawEsc)
      text += rawEsc
      unquotedText += unqEsc
      bashText += rawEsc
      bashUnqText += unqEsc
      if (opActive) {
        if (inDoubleQuotes) {
          operandText += unqEsc
          operandRawText += unqEsc
        } else {
          opExp.addText(next, true)
        }
      } else if (bracketDepth > 0) {
        header += 'x'
      } else {
        headerDead = true
      }
      i += 2
      continue
    }
    if (ch === "'") {
      if (inDoubleQuotes && bracketDepth > 0 && delimMode === 'posix') {
        if (delimState) delimState.ambiguous = true
      } else if (!inDoubleQuotes || (bracketDepth > 0 && delimMode === 'bash')) {
        text += "'"
        bashText += "'"
        if (inDoubleQuotes) {
          unquotedText += "'"
          bashUnqText += "'"
        }
        i++
        let sq = ''
        while (i < n && command[i] !== "'") sq += command[i++]
        text += sq
        unquotedText += sq
        bashText += sq
        bashUnqText += sq
        if (i < n) {
          text += "'"
          bashText += "'"
          if (inDoubleQuotes) {
            unquotedText += "'"
            bashUnqText += "'"
          }
          i++
        }
        if (opActive) opExp.addText(sq, true)
        else if (bracketDepth > 0) header += 'x'
        else headerDead = true
        continue
      }
    }
    if (ch === '"') {
      const dq = readDoubleQuoted(command, i + 1, embedded, delimMode, delimState)
      text += `"${dq.text}"`
      unquotedText += dq.unquotedText
      bashText += `"${dq.text}"`
      bashUnqText += dq.unquotedText
      if (opActive) {
        if (inDoubleQuotes) {
          operandText += dq.operandText
          operandRawText += dq.operandRawText
        } else {
          opExp.addText(dq.operandText, true, dq.operandRawText)
        }
      } else if (bracketDepth > 0) {
        header += 'x'
      } else {
        headerDead = true
      }
      i = dq.end
      continue
    }
    if (ch === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        const sub = readCommandSub(command, next + 1, delimMode, delimState)
        embedded?.push(sub.body)
        if (!opActive) {
          if (bracketDepth > 0) header += 'x'
          else headerDead = true
        }
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded, inDoubleQuotes, delimMode, delimState)
        text += sub.text
        unquotedText += sub.unquotedText
        bashText += sub.bashText
        bashUnqText += sub.bashUnqText
        if (opActive) {
          if (inDoubleQuotes) {
            if (sub.hasOperand) {
              operandText += sub.operandText
              operandRawText += sub.operandRawText
            } else {
              operandRawText += sub.text
            }
          } else if (sub.hasOperand) {
            opExp.addSub(sub.operandSegs)
          } else {
            opExp.addRaw(sub.text)
          }
        } else if (bracketDepth > 0) {
          header += 'x'
        } else {
          headerDead = true
        }
        i = sub.end
        continue
      }
      if (!inDoubleQuotes && command[next] === "'") {
        if (delimMode === 'posix') {
          if (delimState) delimState.ambiguous = true
          text += '$'
          unquotedText += '$'
          bashText += '$'
          bashUnqText += '$'
          if (opActive) opExp.addText('$', true)
          else if (bracketDepth > 0) header += 'x'
          else headerDead = true
          i = next
          continue
        }
        const ansi = readAnsiC(command, next + 1)
        text += `$'${ansi.text}'`
        unquotedText += `'${ansi.text}'`
        bashText += `'${ansi.text}'`
        bashUnqText += ansi.text
        if (opActive) opExp.addText(ansi.text, true)
        else if (bracketDepth > 0) header += 'x'
        else headerDead = true
        i = ansi.end
        continue
      }
      if (command[next] === '"') {
        const dq = readDoubleQuoted(command, next + 1, embedded, delimMode, delimState)
        text += `$"${dq.text}"`
        unquotedText += `$${dq.unquotedText}`
        bashText += `"${dq.text}"`
        bashUnqText += dq.unquotedText
        if (opActive) {
          if (inDoubleQuotes) {
            operandText += dq.operandText
            operandRawText += dq.operandRawText
          } else {
            opExp.addText(dq.operandText, true, dq.operandRawText)
          }
        } else if (bracketDepth > 0) {
          header += 'x'
        } else {
          headerDead = true
        }
        i = dq.end
        continue
      }
    }
    if (ch === '`') {
      const sub = readBacktick(command, i + 1, inDoubleQuotes)
      embedded?.push(sub.body)
      if (!opActive) {
        if (bracketDepth > 0) header += 'x'
        else headerDead = true
      }
      i = sub.end
      continue
    }
    text += ch
    unquotedText += ch
    bashText += ch
    bashUnqText += ch
    i++
    if (opActive) {
      if (inDoubleQuotes) {
        operandText += ch
        operandRawText += ch
      } else if (ch === ' ' || ch === '\t' || ch === '\n') {
        opExp.split()
      } else {
        opExp.addText(ch, true)
      }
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
        continue
      } else {
        header += ch
        if ((ch === '-' || ch === '=' || ch === '+') && PARAM_WORD_OP_END.test(header)) {
          opActive = true
        }
      }
    }
  }
  if (i < n) {
    text += '}'
    unquotedText += '}'
    bashText += '}'
    bashUnqText += '}'
    i++
  }
  return {
    text,
    unquotedText,
    bashText,
    bashUnqText,
    hasOperand: opActive,
    operandText,
    operandRawText,
    operandSegs: opActive && opExp ? opExp.segs : null,
    end: i,
  }
}

function readDoubleQuoted(command, start, embedded, delimMode = 'posix', delimState = null) {
  const n = command.length
  let i = start
  let text = ''
  let unquotedText = ''
  let emptyText = ''
  let operandText = ''
  let operandRawText = ''
  let hasParam = false
  while (i < n && command[i] !== '"') {
    if (command[i] === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === '\n') {
        i += 2
        continue
      }
      const esc = (next === '"' || next === '\\' || next === '$' || next === '`') ? next : `\\${next}`
      text += esc
      unquotedText += esc
      emptyText += esc
      operandText += esc
      operandRawText += esc
      i += 2
      continue
    }
    if (command[i] === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        const sub = readCommandSub(command, next + 1, delimMode, delimState)
        embedded?.push(sub.body)
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded, true, delimMode, delimState)
        hasParam = true
        text += sub.text
        unquotedText += sub.unquotedText
        if (sub.hasOperand) {
          operandText += sub.operandText
          operandRawText += sub.operandRawText
        } else {
          operandRawText += sub.text
        }
        i = sub.end
        continue
      }
    }
    if (command[i] === '`') {
      const sub = readBacktick(command, i + 1, true)
      embedded?.push(sub.body)
      i = sub.end
      continue
    }
    const ch = command[i++]
    text += ch
    unquotedText += ch
    emptyText += ch
    operandText += ch
    operandRawText += ch
  }
  if (i < n) i++
  return { text, unquotedText, emptyText, operandText, operandRawText, hasParam, end: i }
}

// Parse shell words/operators, split simple commands, and retain nested substitutions.
function tokenizeShell(command, delimMode = 'posix', delimState = null) {
  const tokens = []
  const commands = []
  const embedded = []
  const newCmd = () => ({
    args: [],
    vanishSkip: [],
    emptyArgs: [],
    operandArgs: [],
    operandRawArgs: [],
    operandVanishSkip: [],
    hasParam: false,
    stdins: [],
  })
  let cmd = newCmd()
  let cur = ''
  let curUnq = ''
  let curBash = ''
  let curBashUnq = ''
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
    cur += s
    curUnq += s
    curBash += s
    curBashUnq += s
    emptyCur += s
    opExp.addText(s, true)
  }
  const appendDoubleQuoted = (dq, locale = false) => {
    if (dq.hasParam) wordHasParam = true
    cur += dq.text
    curUnq += locale ? `$${dq.unquotedText}` : dq.unquotedText
    curBash += dq.unquotedText
    curBashUnq += dq.unquotedText
    emptyCur += dq.emptyText
    opExp.addText(dq.operandText, true, dq.operandRawText)
  }
  const flush = (asRedir = false) => {
    if (hasToken) {
      if (expectHeredoc) {
        const resolved = resolveHeredocDelim(cur, curUnq, curBash, curBashUnq, quoted, delimMode, delimState)
        heredocs.push({
          delim: resolved.delim,
          stripTabs: heredocStrip,
          quoted: resolved.quoted,
          target: heredocStdin ? cmd.stdins : null,
        })
        expectHeredoc = false
        heredocStdin = false
      } else if (expectHereString) {
        if (heredocStdin) {
          cmd.stdins.push({ text: cur, prefixOnly: false })
          if (wordHasParam) {
            const opRawText = opExp.segs.filter((s) => s.explicit).map((s) => s.raw).join(' ')
            if (opRawText && opRawText !== cur) cmd.stdins.push({ text: opRawText, prefixOnly: false })
            if (emptyCur && emptyCur !== cur && emptyCur !== opRawText) cmd.stdins.push({ text: emptyCur, prefixOnly: true })
          }
        }
        expectHereString = false
        heredocStdin = false
      }
      tokens.push(cur)
      if (!asRedir && !redirTarget) {
        const vanishable = paramOnly && !quoted
        const priorAllAssign = cmd.args.every((a) => /^[A-Za-z_][A-Za-z0-9_]*=/.test(a))
        cmd.args.push(cur)
        cmd.vanishSkip.push(vanishable ? 1 : 0)
        cmd.emptyArgs.push(emptyCur)
        if (wordHasParam) cmd.hasParam = true
        if (!wordHasParam) {
          cmd.operandArgs.push(cur)
          cmd.operandRawArgs.push(cur)
          cmd.operandVanishSkip.push(0)
        } else if (isAssignWord && priorAllAssign) {
          const segs = opExp.segs.filter((s) => s.explicit)
          cmd.operandArgs.push(segs.map((s) => s.text).join(' '))
          cmd.operandRawArgs.push(segs.map((s) => s.raw).join(' '))
          cmd.operandVanishSkip.push(0)
        } else {
          const expanded = opExp.segs.filter((s) => s.explicit)
          const m = expanded.length
          for (let idx = 0; idx < m; idx++) {
            cmd.operandArgs.push(expanded[idx].text)
            cmd.operandRawArgs.push(expanded[idx].raw)
            cmd.operandVanishSkip.push(vanishable && idx === 0 ? m : 0)
          }
        }
      }
      if (redirTarget) redirTarget = false
      cur = ''
      curUnq = ''
      curBash = ''
      curBashUnq = ''
      emptyCur = ''
      opExp = makeExpander()
      wordHasParam = false
      isAssignWord = false
      hasToken = false
      quoted = false
      paramOnly = false
      redirWord = false
    } else if (redirTarget && redirWord) {
      redirTarget = false
      redirWord = false
      expectHereString = false
      heredocStdin = false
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
      const isFd = hasToken && !quoted && (/^\d+$/.test(cur) || /^\{[A-Za-z_][A-Za-z0-9_]*\}$/.test(cur))
      const stdinFd = !isFd || cur === '0'
      flush(isFd)
      if (ch === '<') {
        if (command.startsWith('<<-', i)) {
          expectHeredoc = true
          heredocStrip = true
          heredocStdin = stdinFd
          i += 3
        } else if (command.startsWith('<<<', i)) {
          expectHereString = true
          heredocStdin = stdinFd
          i += 3
        } else if (command[i + 1] === '<') {
          expectHeredoc = true
          heredocStrip = false
          heredocStdin = stdinFd
          i += 2
        } else if (command[i + 1] === '&' || command[i + 1] === '>') {
          i += 2
        } else {
          i++
        }
      } else {
        if (command[i + 1] === '>' || command[i + 1] === '&' || command[i + 1] === '|') i += 2
        else i++
      }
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
    if (ch === '\n') {
      flush()
      redirTarget = false
      redirWord = false
      expectHeredoc = false
      expectHereString = false
      heredocStdin = false
      endCommand()
      i++
      if (heredocs.length) i = consumeHeredocs(command, i, heredocs, embedded, delimMode, delimState)
      continue
    }
    if (/[;|&()]/.test(ch)) {
      flush()
      redirTarget = false
      redirWord = false
      expectHeredoc = false
      expectHereString = false
      heredocStdin = false
      endCommand()
      i++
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
        hasToken = true
        wordHasParam = true
        cur += sub.text
        curUnq += sub.unquotedText
        curBash += sub.bashText
        curBashUnq += sub.bashUnqText
        if (sub.hasOperand) {
          opExp.addSub(sub.operandSegs)
        } else {
          opExp.addRaw(sub.text)
        }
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
        hasToken = true
        quoted = true
        paramOnly = false
        const ansi = readAnsiC(command, next + 1)
        appendLiteral(ansi.text)
        i = ansi.end
        continue
      }
      if (command[next] === '"') {
        hasToken = true
        quoted = true
        paramOnly = false
        const dq = readDoubleQuoted(command, next + 1, embedded, delimMode, delimState)
        appendDoubleQuoted(dq, true)
        i = dq.end
        continue
      }
    }
    if (ch === "'") {
      hasToken = true
      quoted = true
      paramOnly = false
      i++
      let sq = ''
      while (i < n && command[i] !== "'") sq += command[i++]
      appendLiteral(sq)
      if (i < n) i++
      continue
    }
    if (ch === '"') {
      hasToken = true
      quoted = true
      paramOnly = false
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
      hasToken = true
      quoted = true
      paramOnly = false
      appendLiteral(command[i + 1])
      i += 2
      continue
    }
    if (ch === '=' && !quoted && !wordHasParam && /^[A-Za-z_][A-Za-z0-9_]*$/.test(cur)) {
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

const EXEC_PREFIX = new Set(['env', 'command', 'exec', 'nohup', 'nice', 'time', 'timeout', 'sudo', 'xargs', 'if', 'while', 'until', 'coproc', 'builtin', '!', '{', 'then', 'do', 'else', 'elif'])
const PREFIX_ARG_FLAGS = {
  env: new Set(['-u', '-C', '-S', '-P', '-a', '--unset', '--chdir', '--split-string', '--argv0', '--block-signal', '--default-signal', '--ignore-signal']),
  exec: new Set(['-a']),
  nice: new Set(['-n', '--adjustment']),
  timeout: new Set(['-s', '-k', '--signal', '--kill-after']),
  sudo: new Set(['-u', '-g', '-C', '-h', '-p', '-t', '-r', '-U', '-D', '-R', '-T', '--user', '--group', '--close-from', '--host', '--prompt', '--type', '--role', '--other-user', '--chdir', '--chroot', '--command-timeout']),
  xargs: new Set(['-I', '-L', '-n', '-P', '-s', '-E', '-d', '-a', '-R', '-S', '-J', '--arg-file', '--delimiter', '--max-args', '--max-procs', '--max-chars', '--process-slot-var']),
}
const XARGS_CLUSTER_ARG_RE = /^-[0tprxov]*[ILnPsEdaRSJ]$/
const ENV_VAR_RE = /^\$\{[A-Za-z_][A-Za-z0-9_]*\}/

function splitEnvString(str) {
  const args = []
  const emptyArgs = []
  let cur = ''
  let emptyCur = ''
  let hasTok = false
  const appendBoth = (s) => {
    cur += s
    emptyCur += s
  }
  const flush = () => {
    if (!hasTok) return
    args.push(cur)
    emptyArgs.push(emptyCur)
    cur = ''
    emptyCur = ''
    hasTok = false
  }
  const n = str.length
  for (let i = 0; i < n; ) {
    const ch = str[i]
    if (ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r') {
      flush()
      i++
      continue
    }
    if (ch === '#' && !hasTok) break
    if (ch === "'") {
      hasTok = true
      i++
      while (i < n && str[i] !== "'") appendBoth(str[i++])
      if (i < n) i++
      continue
    }
    if (ch === '"') {
      hasTok = true
      i++
      while (i < n && str[i] !== '"') {
        if (str[i] === '\\' && i + 1 < n) {
          const next = str[i + 1]
          if (next === 'c') {
            flush()
            return { args, emptyArgs }
          }
          if (next === '_') appendBoth(' ')
          else if (next === 't') appendBoth('\t')
          else if (next === 'n') appendBoth('\n')
          else if (next === 'r') appendBoth('\r')
          else if (next === 'f') appendBoth('\f')
          else if (next === 'v') appendBoth('\v')
          else appendBoth(next)
          i += 2
          continue
        }
        if (str[i] === '$') {
          const m = ENV_VAR_RE.exec(str.slice(i))
          if (m) {
            cur += m[0]
            i += m[0].length
            continue
          }
        }
        appendBoth(str[i++])
      }
      if (i < n) i++
      continue
    }
    if (ch === '\\' && i + 1 < n) {
      const next = str[i + 1]
      if (next === 'c') {
        flush()
        return { args, emptyArgs }
      }
      if (next === '_') {
        flush()
        i += 2
        continue
      }
      hasTok = true
      if (next === 't') appendBoth('\t')
      else if (next === 'n') appendBoth('\n')
      else if (next === 'r') appendBoth('\r')
      else if (next === 'f') appendBoth('\f')
      else if (next === 'v') appendBoth('\v')
      else appendBoth(next)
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

const ENV_LONG_VALUE_FLAGS = new Set(['--unset', '--chdir', '--argv0', '--block-signal', '--default-signal', '--ignore-signal'])
const ENV_SHORT_VALUE_FLAGS = new Set(['u', 'C', 'a', 'P'])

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
      if (arg === '--split-string') {
        return collectSplit(j + 1)
      }
      if (ENV_LONG_VALUE_FLAGS.has(arg)) j++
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
      if (ENV_SHORT_VALUE_FLAGS.has(ch)) {
        if (k + 1 === arg.length) j++
        break
      }
    }
  }
  return []
}

function isShellPrefix(args, end, vanishSkip) {
  for (let k = 0; k < end; k++) {
    const tok = args[k]
    const skip = vanishSkip?.[k] ?? 0
    if (skip && k + skip <= end) {
      k += skip - 1
      continue
    }
    if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(tok)) continue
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
          while (k + 1 < end) {
            const argSkip = vanishSkip?.[k + 1] ?? 0
            if (!argSkip || k + 1 + argSkip >= end) break
            k += argSkip
          }
          if (k + 1 >= end) {
            if (flagSkip && flagPos + flagSkip <= end) {
              k = flagPos + flagSkip - 1
              continue
            }
            return false
          }
          k++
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
      while (k + 1 < end) {
        const argSkip = vanishSkip?.[k + 1] ?? 0
        if (!argSkip || k + 1 + argSkip >= end) break
        k += argSkip
      }
      if (k + 1 >= end) return false
      k++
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
        if (hasC) {
          for (let k = j + 1; k < tokens.length; ) {
            out.push(scriptTokens[k])
            const skip = vanishSkip?.[k] ?? 0
            if (!skip) break
            k += skip
          }
        } else if (hasS || j + 1 >= tokens.length) {
          readsStdin = true
        } else {
          let allVanish = true
          for (let k = j + 1; k < tokens.length; ) {
            if (isKsh) out.push(scriptTokens[k])
            const skip = vanishSkip?.[k] ?? 0
            if (!skip) {
              allVanish = false
              break
            }
            k += skip
          }
          if (allVanish) readsStdin = true
        }
        return
      }
      if (arg.startsWith('--') && arg.length > 2) {
        if (arg === '--rcfile' || arg === '--init-file' || (isZsh && arg === '--emulate')) j++
        continue
      }
      if (shortRe.test(arg)) {
        const isDash = arg[0] === '-'
        if (isZsh) {
          for (let k = 1; k < arg.length; k++) {
            const ch = arg[k]
            if (ch === 'o') {
              if (k === arg.length - 1) j++
              break
            }
            if (isDash && ch === 'c') hasC = true
            if (ch === 's') hasS = isDash
          }
          continue
        }
        if (isKsh) {
          for (let k = 1; k < arg.length; k++) {
            const ch = arg[k]
            if (ch === 'o') {
              if (k === arg.length - 1) {
                const next = tokens[j + 1]
                if (next === '-' || (next && next[0] !== '-' && next[0] !== '+')) j++
              }
              break
            }
            if (ch === 'R') {
              if (k === arg.length - 1) j++
              break
            }
            if (isDash && ch === 'c') hasC = true
            if (ch === 's') hasS = isDash
          }
          continue
        }
        let oIdx = -1
        for (let k = 1; k < arg.length; k++) {
          if (arg[k] === 'o' || arg[k] === 'O') {
            oIdx = k
            break
          }
        }
        const pureLetters = /^[-+][A-Za-z]+$/.test(arg)
        if (oIdx >= 0 && oIdx < arg.length - 1 && mode === 'auto') {
          if (pureLetters) scan(j, hasC, hasS, 'cluster')
          scan(j, hasC, hasS, 'attached')
          return
        }
        if (mode === 'attached' || !pureLetters) {
          for (let k = 1; k < arg.length; k++) {
            const ch = arg[k]
            if (ch === 'o' || ch === 'O') {
              if (k === arg.length - 1) j++
              break
            }
            if (isDash && ch === 'c') hasC = true
            if (ch === 's') hasS = isDash
          }
          continue
        }
        let extra = 0
        for (let k = 1; k < arg.length; k++) {
          const ch = arg[k]
          if (ch === 'o' || ch === 'O') {
            extra++
          } else if (isDash && ch === 'c') {
            hasC = true
          } else if (ch === 's') {
            hasS = isDash
          }
        }
        j += extra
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
        const expKey = JSON.stringify(['E', prefixOnly ? 1 : 0, nextScriptPrefixOnly ? 1 : 0, expanded.args, expanded.scriptArgs, expanded.vanishSkip, stdins])
        const prevExp = visited.get(expKey)
        if (prevExp === undefined || prevExp > depth + 1) {
          visited.set(expKey, depth + 1)
          const sub = matchCommand(expanded.args, stdins, gates, depth + 1, expanded.vanishSkip, prefixOnly, expanded.scriptArgs, visited, nextScriptPrefixOnly)
          if (sub) return sub
        }
        if (expanded.emptyArgs.some((a, idx) => a !== expanded.args[idx])) {
          const emptyKey = JSON.stringify(['E', 1, nextScriptPrefixOnly ? 1 : 0, expanded.emptyArgs, expanded.scriptArgs, expanded.vanishSkip, stdins])
          const prevEmpty = visited.get(emptyKey)
          if (prevEmpty === undefined || prevEmpty > depth + 1) {
            visited.set(emptyKey, depth + 1)
            const emptySub = matchCommand(expanded.emptyArgs, stdins, gates, depth + 1, expanded.vanishSkip, true, expanded.scriptArgs, visited, nextScriptPrefixOnly)
            if (emptySub) return emptySub
          }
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
  for (const { args: cmdArgs, vanishSkip, emptyArgs, operandArgs, operandRawArgs, operandVanishSkip, hasParam, stdins } of commands) {
    const sub = matchCommand(cmdArgs, stdins, gates, depth, vanishSkip, prefixOnly, cmdArgs, visited, prefixOnly)
    if (sub) return sub
    if (hasParam) {
      const emptyHit = matchCommand(emptyArgs, stdins, gates, depth, vanishSkip, true, cmdArgs, visited, prefixOnly)
      if (emptyHit) return emptyHit
      const operandHit = matchCommand(operandArgs, stdins, gates, depth, operandVanishSkip, true, operandRawArgs, visited, prefixOnly)
      if (operandHit) return operandHit
    }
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
