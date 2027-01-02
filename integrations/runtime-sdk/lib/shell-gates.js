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

function scanHeredocBody(body, embedded) {
  const n = body.length
  let i = 0
  while (i < n) {
    if (body[i] === '\\' && i + 1 < n) {
      i += 2
      continue
    }
    if (body[i] === '$') {
      const next = skipLineCont(body, i + 1)
      if (body[next] === '(') {
        const sub = readCommandSub(body, next + 1)
        embedded.push(sub.body)
        i = sub.end
        continue
      }
      if (body[next] === '{') {
        const sub = readParamSub(body, next + 1, embedded, true)
        i = sub.end
        continue
      }
    }
    if (body[i] === '`') {
      const sub = readBacktick(body, i + 1, false)
      embedded.push(sub.body)
      i = sub.end
      continue
    }
    i++
  }
}

function heredocDelims(a, b, c) {
  const out = [a]
  if (b !== undefined && b !== a) out.push(b)
  if (c !== undefined && c !== a && c !== b) out.push(c)
  return out
}

function consumeHeredocs(command, start, heredocs, embedded) {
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
      if (hd.delims ? hd.delims.includes(line) : line === hd.delim) {
        bodyEnd = i
        i = nl >= 0 ? nl + 1 : n
        break
      }
      i = nl >= 0 ? nl + 1 : n
    }
    const body = command.slice(bodyStart, bodyEnd)
    if (hd.target) hd.target.push(body)
    if (!hd.quoted && embedded) scanHeredocBody(body, embedded)
  }
  heredocs.length = 0
  return i
}

function readCommandSub(command, start) {
  const n = command.length
  let i = start
  let depth = 1
  let cmdPos = true
  let word = ''
  let wordUnq = ''
  let wordBash = ''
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
  }
  const finishWord = () => {
    if (!hasWord) return
    if (expectHeredoc) {
      heredocs.push({ delims: heredocDelims(word, wordUnq, wordBash), stripTabs: heredocStrip, quoted: wordQuoted })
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
      if (heredocs.length) i = consumeHeredocs(command, i, heredocs, null)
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
        hasWord = true
        wordQuoted = true
        const ansi = readAnsiC(command, next + 1)
        appendWord(ansi.text)
        i = ansi.end
        continue
      }
      if (command[next] === '(') {
        hasWord = true
        i = readCommandSub(command, next + 1).end
        continue
      }
      if (command[next] === '{') {
        hasWord = true
        const sub = readParamSub(command, next + 1, null, false)
        word += sub.text
        wordUnq += sub.unquotedText
        wordBash += sub.bashText
        i = sub.end
        continue
      }
      if (command[next] === '"') {
        hasWord = true
        wordQuoted = true
        const dq = readDoubleQuoted(command, next + 1, null)
        word += dq.text
        wordUnq += dq.unquotedText
        wordBash += dq.text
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
      const dq = readDoubleQuoted(command, i + 1, null)
      word += dq.text
      wordUnq += dq.unquotedText
      wordBash += dq.text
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
  const segs = [{ text: '', explicit: false }]
  return {
    segs,
    addText(s, explicit = true) {
      const last = segs[segs.length - 1]
      last.text += s
      if (explicit || s.length > 0) last.explicit = true
    },
    split() {
      const last = segs[segs.length - 1]
      if (last.explicit) segs.push({ text: '', explicit: false })
      else if (segs.length === 1) last.leadingSplit = true
    },
    addSub(subSegs) {
      if (!subSegs || subSegs.length === 0) return
      for (let idx = 0; idx < subSegs.length; idx++) {
        const piece = subSegs[idx]
        if (idx > 0 || piece.leadingSplit) this.split()
        if (piece.explicit || piece.text.length > 0) this.addText(piece.text, piece.explicit)
      }
    },
  }
}

function readParamSub(command, start, embedded, inDoubleQuotes = true) {
  const n = command.length
  let i = start
  let text = '${'
  let unquotedText = '${'
  let bashText = '${'
  let header = ''
  let headerDead = false
  let inBracket = false
  let opActive = false
  let operandText = ''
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
      if (opActive) {
        if (inDoubleQuotes) operandText += unqEsc
        else opExp.addText(next, true)
      } else {
        headerDead = true
      }
      i += 2
      continue
    }
    if (!inDoubleQuotes && ch === "'") {
      text += "'"
      bashText += "'"
      i++
      let sq = ''
      while (i < n && command[i] !== "'") sq += command[i++]
      text += sq
      unquotedText += sq
      bashText += sq
      if (i < n) {
        text += "'"
        bashText += "'"
        i++
      }
      if (opActive) opExp.addText(sq, true)
      else headerDead = true
      continue
    }
    if (ch === '"') {
      const dq = readDoubleQuoted(command, i + 1, embedded)
      text += `"${dq.text}"`
      unquotedText += dq.unquotedText
      bashText += `"${dq.text}"`
      if (opActive) {
        if (inDoubleQuotes) operandText += dq.operandText
        else opExp.addText(dq.operandText, true)
      } else {
        headerDead = true
      }
      i = dq.end
      continue
    }
    if (ch === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        const sub = readCommandSub(command, next + 1)
        embedded?.push(sub.body)
        if (!opActive) headerDead = true
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded, inDoubleQuotes)
        text += sub.text
        unquotedText += sub.unquotedText
        bashText += sub.bashText
        if (opActive) {
          if (inDoubleQuotes) {
            if (sub.hasOperand) operandText += sub.operandText
          } else if (sub.hasOperand) {
            opExp.addSub(sub.operandSegs)
          }
        } else {
          headerDead = true
        }
        i = sub.end
        continue
      }
      if (!inDoubleQuotes && command[next] === "'") {
        const ansi = readAnsiC(command, next + 1)
        const rawEnd = ansi.end > next + 1 && command[ansi.end - 1] === "'" ? ansi.end - 1 : ansi.end
        const rawSq = command.slice(next + 1, rawEnd)
        text += `$'${ansi.text}'`
        unquotedText += `$${rawSq}`
        bashText += `'${ansi.text}'`
        if (opActive) opExp.addText(ansi.text, true)
        else headerDead = true
        i = ansi.end
        continue
      }
      if (command[next] === '"') {
        const dq = readDoubleQuoted(command, next + 1, embedded)
        text += `$"${dq.text}"`
        unquotedText += `$${dq.unquotedText}`
        bashText += `"${dq.text}"`
        if (opActive) {
          if (inDoubleQuotes) operandText += dq.operandText
          else opExp.addText(dq.operandText, true)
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
      if (!opActive) headerDead = true
      i = sub.end
      continue
    }
    text += ch
    unquotedText += ch
    bashText += ch
    i++
    if (opActive) {
      if (inDoubleQuotes) operandText += ch
      else if (ch === ' ' || ch === '\t' || ch === '\n') opExp.split()
      else opExp.addText(ch, true)
    } else if (!headerDead) {
      if (!inBracket && ch === '[') inBracket = true
      else if (inBracket && ch === ']') inBracket = false
      else if (!inBracket && (ch === '\n' || ch === '\r' || ch === ' ' || ch === '\t')) {
        headerDead = true
        continue
      }
      header += ch
      if (!inBracket && (ch === '-' || ch === '=' || ch === '+') && PARAM_WORD_OP_END.test(header)) {
        opActive = true
      }
    }
  }
  if (i < n) {
    text += '}'
    unquotedText += '}'
    bashText += '}'
    i++
  }
  return {
    text,
    unquotedText,
    bashText,
    hasOperand: opActive,
    operandText,
    operandSegs: opActive && opExp ? opExp.segs : null,
    end: i,
  }
}

function readDoubleQuoted(command, start, embedded) {
  const n = command.length
  let i = start
  let text = ''
  let unquotedText = ''
  let emptyText = ''
  let operandText = ''
  let hasParam = false
  let hasOperand = false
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
      i += 2
      continue
    }
    if (command[i] === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        const sub = readCommandSub(command, next + 1)
        embedded?.push(sub.body)
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded, true)
        hasParam = true
        text += sub.text
        unquotedText += sub.unquotedText
        if (sub.hasOperand) {
          hasOperand = true
          operandText += sub.operandText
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
  }
  if (i < n) i++
  return { text, unquotedText, emptyText, operandText, hasParam, hasOperand, end: i }
}

// Parse shell words/operators, split simple commands, and retain nested substitutions.
function tokenizeShell(command) {
  const tokens = []
  const commands = []
  const embedded = []
  const newCmd = () => ({
    args: [],
    vanishables: [],
    emptyArgs: [],
    operandArgs: [],
    operandRawArgs: [],
    operandVanishables: [],
    hasParam: false,
    stdins: [],
  })
  let cmd = newCmd()
  let cur = ''
  let curUnq = ''
  let curBash = ''
  let emptyCur = ''
  let opExp = makeExpander()
  let wordHasParam = false
  let wordHasOperand = false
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
    emptyCur += s
    opExp.addText(s, true)
  }
  const appendDoubleQuoted = (dq) => {
    if (dq.hasParam) wordHasParam = true
    if (dq.hasOperand) wordHasOperand = true
    cur += dq.text
    curUnq += dq.unquotedText
    curBash += dq.text
    emptyCur += dq.emptyText
    opExp.addText(dq.operandText, true)
  }
  const flush = (asRedir = false) => {
    if (hasToken) {
      if (expectHeredoc) {
        heredocs.push({
          delims: heredocDelims(cur, curUnq, curBash),
          stripTabs: heredocStrip,
          quoted,
          target: heredocStdin ? cmd.stdins : null,
        })
        expectHeredoc = false
        heredocStdin = false
      } else if (expectHereString) {
        if (heredocStdin) {
          cmd.stdins.push(cur)
          if (wordHasParam) {
            const opText = opExp.segs.filter((s) => s.explicit).map((s) => s.text).join(' ')
            if (opText && opText !== cur) cmd.stdins.push(opText)
            if (emptyCur && emptyCur !== cur && emptyCur !== opText) cmd.stdins.push(emptyCur)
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
        cmd.vanishables.push(vanishable)
        cmd.emptyArgs.push(emptyCur)
        if (wordHasParam) cmd.hasParam = true
        if (!wordHasParam) {
          cmd.operandArgs.push(cur)
          cmd.operandRawArgs.push(cur)
          cmd.operandVanishables.push(false)
        } else if (isAssignWord && priorAllAssign) {
          const joined = opExp.segs.filter((s) => s.explicit).map((s) => s.text).join(' ')
          cmd.operandArgs.push(joined)
          cmd.operandRawArgs.push(wordHasOperand ? joined : cur)
          cmd.operandVanishables.push(false)
        } else {
          const expanded = opExp.segs.filter((s) => s.explicit).map((s) => s.text)
          const opVanish = vanishable && expanded.length === 1
          for (const w of expanded) {
            cmd.operandArgs.push(w)
            cmd.operandRawArgs.push(wordHasOperand ? w : cur)
            cmd.operandVanishables.push(opVanish)
          }
        }
      }
      if (redirTarget) redirTarget = false
      cur = ''
      curUnq = ''
      curBash = ''
      emptyCur = ''
      opExp = makeExpander()
      wordHasParam = false
      wordHasOperand = false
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
      const sub = readCommandSub(command, i + 2)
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
      if (heredocs.length) i = consumeHeredocs(command, i, heredocs, embedded)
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
        const sub = readCommandSub(command, next + 1)
        embedded.push(sub.body)
        if (redirTarget) redirWord = true
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded, false)
        if (!hasToken) paramOnly = true
        hasToken = true
        wordHasParam = true
        cur += sub.text
        curUnq += sub.unquotedText
        curBash += sub.bashText
        if (sub.hasOperand) {
          wordHasOperand = true
          opExp.addSub(sub.operandSegs)
        }
        i = sub.end
        continue
      }
      if (command[next] === "'") {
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
        const dq = readDoubleQuoted(command, next + 1, embedded)
        appendDoubleQuoted(dq)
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
      const dq = readDoubleQuoted(command, i + 1, embedded)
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

const EXEC_PREFIX = new Set(['env', 'command', 'exec', 'nohup', 'nice', 'time', 'timeout', 'sudo', '!', '{', 'then', 'do', 'else', 'elif'])
const PREFIX_ARG_FLAGS = {
  env: new Set(['-u', '-C', '-S', '-P', '--unset', '--chdir', '--split-string', '--argv0', '--block-signal', '--default-signal', '--ignore-signal']),
  exec: new Set(['-a']),
  nice: new Set(['-n']),
  timeout: new Set(['-s', '-k']),
  sudo: new Set(['-u', '-g', '-C', '-h', '-p', '-t']),
}

function splitEnvString(str) {
  const out = []
  let cur = ''
  let hasTok = false
  const flush = () => {
    if (!hasTok) return
    out.push(cur)
    cur = ''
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
      while (i < n && str[i] !== "'") cur += str[i++]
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
            return out
          }
          if (next === '_') cur += ' '
          else if (next === 't') cur += '\t'
          else if (next === 'n') cur += '\n'
          else if (next === 'r') cur += '\r'
          else if (next === 'f') cur += '\f'
          else if (next === 'v') cur += '\v'
          else cur += next
          i += 2
          continue
        }
        cur += str[i++]
      }
      if (i < n) i++
      continue
    }
    if (ch === '\\' && i + 1 < n) {
      const next = str[i + 1]
      if (next === 'c') {
        flush()
        return out
      }
      if (next === '_') {
        flush()
        i += 2
        continue
      }
      hasTok = true
      if (next === 't') cur += '\t'
      else if (next === 'n') cur += '\n'
      else if (next === 'r') cur += '\r'
      else if (next === 'f') cur += '\f'
      else if (next === 'v') cur += '\v'
      else cur += next
      i += 2
      continue
    }
    hasTok = true
    cur += ch
    i++
  }
  flush()
  return out
}

const ENV_LONG_VALUE_FLAGS = new Set(['--unset', '--chdir', '--argv0', '--block-signal', '--default-signal', '--ignore-signal'])
const ENV_SHORT_VALUE_FLAGS = new Set(['u', 'C', 'a', 'P'])

function envSplitExpansions(cmdArgs, envIdx, vanishables) {
  if (!isShellPrefix(cmdArgs, envIdx, vanishables)) return []
  const build = (str, restStart) => {
    const parts = splitEnvString(str)
    const tailArgs = cmdArgs.slice(restStart)
    const tailVanishables = vanishables ? vanishables.slice(restStart) : tailArgs.map(() => false)
    return {
      args: ['env', ...parts, ...tailArgs],
      vanishables: [false, ...parts.map(() => false), ...tailVanishables],
    }
  }
  const collectSplit = (argStart) => {
    const results = []
    for (let m = argStart; m < cmdArgs.length; m++) {
      const parts = splitEnvString(cmdArgs[m])
      if (parts.length > 0 || !vanishables?.[m]) {
        const tailArgs = cmdArgs.slice(m + 1)
        const tailVanishables = vanishables ? vanishables.slice(m + 1) : tailArgs.map(() => false)
        results.push({
          args: ['env', ...parts, ...tailArgs],
          vanishables: [false, ...parts.map(() => false), ...tailVanishables],
        })
      }
      if (!vanishables?.[m]) break
    }
    return results
  }
  for (let j = envIdx + 1; j < cmdArgs.length; j++) {
    const arg = cmdArgs[j]
    if (arg === '--') return []
    if (arg === '-') continue
    if (!arg.startsWith('-')) {
      if (vanishables?.[j]) continue
      return []
    }
    if (arg.startsWith('--')) {
      if (arg.startsWith('--split-string=')) {
        return [build(arg.slice('--split-string='.length), j + 1)]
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
          return [build(arg.slice(k + 1), j + 1)]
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

function isShellPrefix(args, end, vanishables) {
  for (let k = 0; k < end; k++) {
    const tok = args[k]
    if (vanishables?.[k] || /^[A-Za-z_][A-Za-z0-9_]*=/.test(tok)) continue
    const w = basenameOf(tok)
    if (!EXEC_PREFIX.has(w)) return false
    const takeArg = PREFIX_ARG_FLAGS[w]
    while (k + 1 < end && (args[k + 1].startsWith('-') || vanishables?.[k + 1])) {
      const flag = args[++k]
      if (vanishables?.[k]) continue
      if (flag === '--') break
      if (takeArg?.has(flag)) {
        while (k + 1 < end && vanishables?.[k + 1]) k++
        if (k + 1 >= end) return false
        k++
      }
    }
    if (w === 'timeout') {
      while (k + 1 < end && vanishables?.[k + 1]) k++
      if (k + 1 >= end) return false
      k++
    }
  }
  return true
}

function shellCommandArgs(tokens, start, base, vanishables, scriptTokens = tokens) {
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
          for (let k = j + 1; k < tokens.length; k++) {
            out.push(scriptTokens[k])
            if (!vanishables?.[k]) break
          }
        } else if (hasS || j + 1 >= tokens.length) {
          readsStdin = true
        } else {
          let allVanish = true
          for (let k = j + 1; k < tokens.length; k++) {
            if (isKsh) out.push(scriptTokens[k])
            if (!vanishables?.[k]) {
              allVanish = false
              break
            }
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
        if (vanishables?.[j]) continue
        return
      }
      if (vanishables?.[j]) {
        if (isKsh && !hasS) out.push(scriptTokens[j])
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

function matchCommand(cmdArgs, stdins, gates, depth, vanishables, prefixOnly = false, scriptArgs = cmdArgs) {
  if (depth > 4) return undefined
  for (let i = 0; i < cmdArgs.length; i++) {
    if (prefixOnly && !isShellPrefix(cmdArgs, i, vanishables)) continue
    if (prefixOnly) {
      const direct = matchTokens([cmdArgs[i]], gates)
      if (direct) return direct
    }
    const base = basenameOf(cmdArgs[i])
    if (base === 'eval' && i + 1 < cmdArgs.length) {
      const sub = matchShellGate(scriptArgs.slice(i + 1).join(' '), gates, depth + 1)
      if (sub) return sub
    } else if (base === 'env') {
      for (const expanded of envSplitExpansions(cmdArgs, i, vanishables)) {
        if (!prefixOnly) {
          const direct = matchTokens(expanded.args, gates)
          if (direct) return direct
        }
        const sub = matchCommand(expanded.args, stdins, gates, depth + 1, expanded.vanishables, prefixOnly)
        if (sub) return sub
        const envEmptyArgs = expanded.args.map((a) => a.replace(/\$\{[A-Za-z_][A-Za-z0-9_]*\}/g, ''))
        if (envEmptyArgs.some((a, idx) => a !== expanded.args[idx])) {
          const emptySub = matchCommand(envEmptyArgs, stdins, gates, depth + 1, expanded.vanishables, true, expanded.args)
          if (emptySub) return emptySub
        }
      }
    } else if (SHELL_BINARIES.has(base)) {
      const { inline, readsStdin } = shellCommandArgs(cmdArgs, i + 1, base, vanishables, scriptArgs)
      for (const inner of inline) {
        const sub = matchShellGate(inner, gates, depth + 1)
        if (sub) return sub
      }
      if (readsStdin && stdins.length && (prefixOnly || isShellPrefix(cmdArgs, i, vanishables))) {
        for (const inner of stdins) {
          const sub = matchShellGate(inner, gates, depth + 1)
          if (sub) return sub
        }
      }
    }
  }
  return undefined
}

// Find a gate hit, including nested commands.
export function matchShellGate(command, gates, depth = 0) {
  if (depth > 4 || typeof command !== 'string' || !command.trim() || !Array.isArray(gates) || gates.length === 0) {
    return undefined
  }
  const { tokens, commands, embedded } = tokenizeShell(command)
  const direct = matchTokens(tokens, gates)
  if (direct) return direct
  // Check eval, env -S, nested shells and substitutions.
  for (const { args: cmdArgs, vanishables, emptyArgs, operandArgs, operandRawArgs, operandVanishables, hasParam, stdins } of commands) {
    const sub = matchCommand(cmdArgs, stdins, gates, depth, vanishables)
    if (sub) return sub
    if (hasParam) {
      const emptyHit = matchCommand(emptyArgs, stdins, gates, depth, vanishables, true, cmdArgs)
      if (emptyHit) return emptyHit
      const operandHit = matchCommand(operandArgs, stdins, gates, depth, operandVanishables, true, operandRawArgs)
      if (operandHit) return operandHit
    }
  }
  for (const inner of embedded) {
    const sub = matchShellGate(inner, gates, depth + 1)
    if (sub) return sub
  }
  return gates.find((g) => g.re?.test(command))
}
