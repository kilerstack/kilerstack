// Shared by deliver, ui and unsubscribe (each function directory is standalone, so each has a copy):
// the settings, the signed unsubscribe link, the message and a small SMTP client.
import type postgres from 'npm:postgres@3.4.5'

type Sql = ReturnType<typeof postgres>
const enc = new TextEncoder()
const PRE = 'PLUGIN_EMAIL_CAMPAIGNS_'

export const setting = (key: string) => (Deno.env.get(`${PRE}SETTING_${key.toUpperCase()}`) ?? '').trim()

// An address that is safe in a header and an SMTP command: ASCII, one @, no spaces or brackets.
export const isEmail = (s: string) => s.length <= 254 && /^[!-;=?-~]+@[a-z0-9-]+(\.[a-z0-9-]+)+$/i.test(s) && s.split('@').length === 2 && !/[<>(),:;"\\[\]]/.test(s)

/** What is missing before any mail can go out. */
export function configProblems(): string[] {
  const out: string[] = []
  if (!setting('from_name') || /[\r\n]/.test(setting('from_name'))) out.push('Set the sender name.')
  if (!isEmail(setting('from_email'))) out.push('Set a valid sender address.')
  if (setting('reply_to') && !isEmail(setting('reply_to'))) out.push('The reply-to address is not valid.')
  if (!setting('sender_address')) out.push('Set the sender name and postal address for the footer.')
  if (!/^https?:\/\/[^\s/?#]+/.test(setting('public_url'))) out.push('Set the public API URL: the unsubscribe links need it.')
  if (setting('smtp_security') !== 'none' && (!Deno.env.get(`${PRE}SMTP_USER`) || !Deno.env.get(`${PRE}SMTP_PASSWORD`))) out.push('Set the secrets SMTP_USER and SMTP_PASSWORD.')
  return out
}

/** Problems of one text; an empty list means it can be sent. */
export function textProblems(html: string): string[] {
  const out: string[] = []
  const names = [...html.matchAll(/\{\{\s*([^{}]*?)\s*\}\}/g)].map((m) => m[1])
  for (const need of ['unsubscribe_url', 'sender_address']) if (!names.includes(need)) out.push(`{{${need}}} is missing.`)
  for (const n of new Set(names)) if (n !== 'unsubscribe_url' && n !== 'sender_address') out.push(`{{${n}}} is not a known placeholder.`)
  if (/<script\b/i.test(html)) out.push('Mail clients block scripts: remove <script>.')
  return out
}

// ---------- unsubscribe links ----------

const hex = (b: ArrayBuffer) => [...new Uint8Array(b)].map((x) => x.toString(16).padStart(2, '0')).join('')

async function hmac(db: Sql, data: string): Promise<string> {
  const [{ value }] = await db`select value from plugin_email_campaigns.link_key`
  const key = await crypto.subtle.importKey('raw', enc.encode(value), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign'])
  return hex(await crypto.subtle.sign('HMAC', key, enc.encode(data)))
}

/** recipient 0 and a nil user make the link of a test mail: it shows the page and changes nothing. */
export async function unsubscribeURL(db: Sql, recipient: number, user: string, locale: string): Promise<string> {
  const id = `${recipient}.${user}`
  return `${setting('public_url').replace(/\/+$/, '')}/functions/v1/email-campaigns-unsubscribe?t=${id}.${await hmac(db, id)}&l=${locale}`
}

export async function readToken(db: Sql, token: string): Promise<{ recipient: number; user: string } | null> {
  const m = /^(\d{1,15})\.([0-9a-f-]{36})\.([0-9a-f]{64})$/.exec(token)
  if (!m) return null
  const want = await hmac(db, `${m[1]}.${m[2]}`)
  let diff = 0
  for (let i = 0; i < 64; i++) diff |= want.charCodeAt(i) ^ m[3].charCodeAt(i)
  return diff === 0 ? { recipient: Number(m[1]), user: m[2] } : null
}

// ---------- the message ----------

const esc = (s: string) => s.replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`)
const b64 = (s: string) => btoa(Array.from(enc.encode(s), (b) => String.fromCharCode(b)).join(''))
const b64lines = (s: string) => b64(s).replace(/.{76}(?=.)/g, '$&\r\n')

// RFC 2047: an encoded word holds at most 75 characters, so cut the text at 39 bytes on a character border.
function word(s: string): string {
  if (/^[\x20-\x7e]*$/.test(s) && !s.includes('=?') && s.length < 60) return s
  const parts: string[] = []
  let cur = ''
  for (const ch of s) {
    if (enc.encode(cur + ch).length > 39) { parts.push(cur); cur = '' }
    cur += ch
  }
  if (cur) parts.push(cur)
  return parts.map((p) => `=?UTF-8?B?${b64(p)}?=`).join('\r\n ')
}

/** The plain text part, made from the HTML. */
export function toText(html: string): string {
  const named: Record<string, string> = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: ' ' }
  return html
    .replace(/<!--[\s\S]*?-->|<(head|style|script|title)\b[\s\S]*?<\/\1>/gi, '')
    .replace(/\s+/g, ' ')
    .replace(/<a\b[^>]*\bhref\s*=\s*(?:"([^"]*)"|'([^']*)')[^>]*>([\s\S]*?)<\/a>/gi, (_, a, b, label) => {
      const text = label.replace(/<[^>]*>/g, '').trim()
      return text ? `${text} (${a ?? b})` : ''
    })
    .replace(/<(br|\/?(?:p|div|h[1-6]|tr|li))\b[^>]*>/gi, '\n')
    .replace(/<[^>]*>/g, '')
    .replace(/&(#\d+|#x[0-9a-f]+|[a-z]+);/gi, (all, e: string) => {
      if (e[0] !== '#') return named[e.toLowerCase()] ?? all
      const n = /^#x/i.test(e) ? parseInt(e.slice(2), 16) : Number(e.slice(1))
      return n > 0 && n <= 0x10ffff ? String.fromCodePoint(n) : ''
    })
    .split('\n').map((l) => l.replace(/[ \t\u00a0]+/g, ' ').trim()).join('\n').replace(/\n{3,}/g, '\n\n').trim()
}

export interface Mail { to: string; subject: string; html: string; unsubscribe: string }

export function buildMessage(m: Mail): string {
  const from = setting('from_email')
  const fill = (s: string) => s.replace(/\{\{\s*unsubscribe_url\s*\}\}/g, () => esc(m.unsubscribe)).replace(/\{\{\s*sender_address\s*\}\}/g, () => esc(setting('sender_address')))
  const html = fill(m.html)
  const boundary = `b_${crypto.randomUUID().replaceAll('-', '')}`
  const name = word(setting('from_name'))
  const part = (type: string, body: string) => `--${boundary}\r\nContent-Type: ${type}; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n${b64lines(body)}\r\n`
  return [
    `From: ${name.startsWith('=?') ? name : `"${name.replace(/["\\]/g, '\\$&')}"`} <${from}>`,
    `To: <${m.to}>`,
    ...(setting('reply_to') ? [`Reply-To: <${setting('reply_to')}>`] : []),
    `Subject: ${word(m.subject)}`,
    `Date: ${new Date().toUTCString().replace('GMT', '+0000')}`,
    `Message-ID: <${crypto.randomUUID()}@${from.split('@')[1]}>`,
    `List-Unsubscribe: <${m.unsubscribe}>`,
    'List-Unsubscribe-Post: List-Unsubscribe=One-Click',
    'MIME-Version: 1.0',
    `Content-Type: multipart/alternative; boundary="${boundary}"`,
    '',
    part('text/plain', toText(html)) + part('text/html', html) + `--${boundary}--\r\n`,
  ].join('\r\n')
}

// ---------- SMTP ----------

/** code 0: no answer (the connection broke or timed out). maybeSent: the text was out before that. */
export class SmtpError extends Error {
  constructor(message: string, readonly code = 0, readonly maybeSent = false) { super(message) }
}

const TIMEOUT_MS = 20_000

function within<T>(p: Promise<T>, what: string): Promise<T> {
  let timer: ReturnType<typeof setTimeout>
  return Promise.race([p, new Promise<never>((_, no) => { timer = setTimeout(() => no(new SmtpError(`${what}: no answer in ${TIMEOUT_MS / 1000} s`)), TIMEOUT_MS) })])
    .finally(() => clearTimeout(timer))
}

export class Smtp {
  private buf = ''
  private constructor(private conn: Deno.Conn) {}

  /** Connects, turns TLS on and signs in. The password never goes over a plain connection. */
  static async open(): Promise<Smtp> {
    const hostname = setting('smtp_host') || 'smtp-relay.brevo.com'
    const port = Number(setting('smtp_port')) || 2525
    const mode = setting('smtp_security') || 'starttls'
    let s: Smtp | undefined
    try {
      s = new Smtp(await within<Deno.Conn>(mode === 'tls' ? Deno.connectTls({ hostname, port }) : Deno.connect({ hostname, port }), 'connect'))
      await s.expect(220, 'greeting')
      await s.command('EHLO kilerstack', 250)
      if (mode === 'starttls') {
        await s.command('STARTTLS', 220)
        s.buf = '' // anything sent before the handshake is not trusted
        s.conn = await within(Deno.startTls(s.conn as Deno.TcpConn, { hostname }), 'STARTTLS')
        await s.command('EHLO kilerstack', 250)
      }
      if (mode !== 'none') {
        await s.command('AUTH LOGIN', 334)
        await s.command(b64(Deno.env.get(`${PRE}SMTP_USER`) ?? ''), 334, 'the user name')
        await s.command(b64(Deno.env.get(`${PRE}SMTP_PASSWORD`) ?? ''), 235, 'the password')
      }
      return s
    } catch (e) {
      s?.close()
      throw e instanceof SmtpError ? e : new SmtpError(`${hostname}:${port}: ${(e as Error).message}`)
    }
  }

  async send(from: string, to: string, message: string): Promise<void> {
    await this.command(`MAIL FROM:<${from}>`, 250)
    await this.command(`RCPT TO:<${to}>`, 250, 'RCPT TO')
    await this.command('DATA', 354)
    try {
      await this.write(message.replace(/^\./gm, '..') + '.\r\n')
      await this.expect(250, 'the message')
    } catch (e) {
      if (e instanceof SmtpError && e.code) throw e // the server answered: it did not take the mail
      throw new SmtpError((e as Error).message, 0, true)
    }
  }

  close() {
    try { this.conn.close() } catch { /* closed already */ }
  }

  private async command(line: string, want: number, label = line.split(' ')[0]): Promise<void> {
    await this.write(line + '\r\n')
    await this.expect(want, label)
  }

  private async write(s: string): Promise<void> {
    const bytes = enc.encode(s)
    await within((async () => { for (let n = 0; n < bytes.length;) n += await this.conn.write(bytes.subarray(n)) })(), 'write')
  }

  private async expect(want: number, label: string): Promise<void> {
    const lines: string[] = []
    for (;;) {
      const nl = this.buf.indexOf('\n')
      if (nl < 0) {
        const chunk = new Uint8Array(4096)
        const n = await within(this.conn.read(chunk), label)
        if (n === null) throw new SmtpError(`${label}: the server closed the connection`)
        this.buf += new TextDecoder().decode(chunk.subarray(0, n))
        if (this.buf.length > 65536) throw new SmtpError(`${label}: the answer is too long`)
        continue
      }
      const line = this.buf.slice(0, nl).trimEnd()
      this.buf = this.buf.slice(nl + 1)
      lines.push(line)
      if (line[3] !== '-') break
    }
    const code = Number(lines[0].slice(0, 3))
    if (code !== want) throw new SmtpError(`${label}: ${lines.join(' ').slice(0, 200)}`, code || 0)
  }
}
