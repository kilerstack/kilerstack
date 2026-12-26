// A tiny SMTP server that keeps every message in memory. No TLS, no auth checks.
//
//   const sink = await startSmtpSink()
//   sink.port                      // listens on 0.0.0.0, so a container can reach it
//   sink.host                      // name a container uses for the host (SMTP_SINK_HOST, default host.docker.internal)
//   await sink.waitFor((m) => m.to.includes('a@example.com'))   // resolves with the message
//   sink.stop()
import net from 'node:net'

export function decodeQP(s) {
  return s.replace(/=\r?\n/g, '').replace(/=([0-9A-F]{2})/g, (_, h) => String.fromCharCode(parseInt(h, 16)))
}

// hook(cmd, line, {from, to}) may answer instead of the sink: a reply line, or 'drop' to cut the connection.
// cmd is EHLO, MAIL, RCPT, DATA, ... and END after the text of a mail.
export async function startSmtpSink({ hook = () => null } = {}) {
  const messages = []
  const waiters = []
  const server = net.createServer((sock) => {
    let buf = ''
    let data = null
    let from = ''
    let to = []
    sock.setEncoding('utf8')
    sock.write('220 sink ESMTP\r\n')
    sock.on('error', () => {})
    sock.on('data', (chunk) => {
      buf += chunk
      for (;;) {
        if (data !== null) {
          const end = buf.indexOf('\r\n.\r\n')
          if (end < 0) return
          data += buf.slice(0, end)
          buf = buf.slice(end + 5)
          const raw = data
          data = null
          const end2 = hook('END', '', { from, to })
          if (end2 === 'drop') { sock.destroy(); return }
          if (end2) { sock.write(end2 + '\r\n'); continue }
          const msg = { from, to: to.slice(), raw, body: decodeQP(raw), at: Date.now() }
          messages.push(msg)
          for (const w of waiters.slice()) if (w.pred(msg)) { waiters.splice(waiters.indexOf(w), 1); w.resolve(msg) }
          sock.write('250 2.0.0 queued\r\n')
          continue
        }
        const nl = buf.indexOf('\r\n')
        if (nl < 0) return
        const line = buf.slice(0, nl)
        buf = buf.slice(nl + 2)
        const cmd = line.slice(0, 4).toUpperCase()
        const own = hook(cmd, line, { from, to })
        if (own === 'drop') { sock.destroy(); return }
        if (own) { sock.write(own + '\r\n'); continue }
        if (cmd === 'EHLO' || cmd === 'HELO') sock.write('250-sink\r\n250 8BITMIME\r\n')
        else if (cmd === 'MAIL') { from = line.replace(/^MAIL FROM:\s*<?([^>\s]*)>?.*$/i, '$1'); to = []; sock.write('250 OK\r\n') }
        else if (cmd === 'RCPT') { to.push(line.replace(/^RCPT TO:\s*<?([^>\s]*)>?.*$/i, '$1')); sock.write('250 OK\r\n') }
        else if (cmd === 'DATA') { data = ''; sock.write('354 go ahead\r\n') }
        else if (cmd === 'QUIT') { sock.write('221 bye\r\n'); sock.end() }
        else if (cmd === 'RSET') { to = []; sock.write('250 OK\r\n') }
        else sock.write('250 OK\r\n')
      }
    })
  })
  await new Promise((resolve) => server.listen(0, '0.0.0.0', resolve))
  return {
    port: server.address().port,
    host: process.env.SMTP_SINK_HOST || 'host.docker.internal',
    messages,
    waitFor(pred, ms = 30000) {
      const hit = messages.find(pred)
      if (hit) return Promise.resolve(hit)
      return new Promise((resolve, reject) => {
        const w = { pred, resolve }
        waiters.push(w)
        setTimeout(() => { const i = waiters.indexOf(w); if (i >= 0) { waiters.splice(i, 1); reject(new Error('no matching mail within ' + ms + ' ms; got ' + messages.length)) } }, ms)
      })
    },
    stop() { server.close(); server.closeAllConnections?.() },
  }
}
