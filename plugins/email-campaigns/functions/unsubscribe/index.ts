// The unsubscribe link of every mail, without a sign-in: the signed token names the user.
//   GET   a page with one button. It changes nothing: mail scanners open links.
//   POST  unsubscribes: the button, or the mail app itself (RFC 8058, List-Unsubscribe-Post).
import postgres from 'npm:postgres@3.4.5'
import { readToken } from './mail.ts'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })

type Text = { title: string; ask: string; button: string; done: string; test: string; bad: string; error: string }
const TEXTS: Record<string, Text> = {
  en: { title: 'Unsubscribe', ask: 'Stop offers and news by email?', button: 'Unsubscribe', done: 'Done. You will not get offers and news by email any more.', test: 'This link is from a test mail. It works and changed nothing.', bad: 'This link is not valid.', error: 'Something went wrong. Please try again later.' },
  tr: { title: 'Abonelikten çık', ask: 'Fırsat ve yenilik e-postalarını almayı bırakmak istiyor musun?', button: 'Abonelikten çık', done: 'Tamam. Artık fırsat ve yenilik e-postası almayacaksın.', test: 'Bu bağlantı bir test e-postasından geldi. Çalışıyor ve hiçbir şeyi değiştirmedi.', bad: 'Bu bağlantı geçerli değil.', error: 'Bir şeyler ters gitti. Lütfen sonra tekrar dene.' },
  es: { title: 'Cancelar suscripción', ask: '¿Quieres dejar de recibir ofertas y novedades por correo?', button: 'Cancelar suscripción', done: 'Listo. Ya no recibirás ofertas ni novedades por correo.', test: 'Este enlace es de un correo de prueba. Funciona y no ha cambiado nada.', bad: 'Este enlace no es válido.', error: 'Algo ha fallado. Inténtalo más tarde.' },
  fr: { title: 'Se désabonner', ask: 'Ne plus recevoir les offres et nouveautés par e-mail ?', button: 'Se désabonner', done: "C'est fait. Tu ne recevras plus d'offres ni de nouveautés par e-mail.", test: "Ce lien vient d'un e-mail de test. Il fonctionne et n'a rien changé.", bad: "Ce lien n'est pas valide.", error: "Une erreur s'est produite. Réessaie plus tard." },
  zh: { title: '退订', ask: '不再通过邮件接收优惠和新消息？', button: '退订', done: '已退订。你将不再收到优惠和新消息邮件。', test: '此链接来自测试邮件。链接有效，未作任何更改。', bad: '此链接无效。', error: '出错了，请稍后再试。' },
}

function html(status: number, lang: string, text: string, button = ''): Response {
  const t = TEXTS[lang]
  const body = `<!doctype html><html lang="${lang}"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex"><title>${t.title}</title>
<style>:root{color-scheme:light dark}body{font:17px/1.5 system-ui,sans-serif;max-width:26rem;margin:18vh auto 0;padding:0 1.5rem;text-align:center}button{font:inherit;font-weight:600;padding:.75rem 1.5rem;border:0;border-radius:.6rem;background:#1f6f4a;color:#fff;cursor:pointer}</style>
<main><p>${text}</p>${button && `<form method="post"><button>${button}</button></form>`}</main></html>`
  return new Response(body, { status, headers: {
    'content-type': 'text/html; charset=utf-8', 'cache-control': 'no-store', 'referrer-policy': 'no-referrer', 'x-content-type-options': 'nosniff',
    'content-security-policy': "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'",
  } })
}

Deno.serve(async (req) => {
  const q = new URL(req.url).searchParams
  const l = q.get('l') ?? ''
  const lang = Object.hasOwn(TEXTS, l) ? l : 'en'
  const t = TEXTS[lang]
  if (req.method !== 'GET' && req.method !== 'POST') return html(405, lang, t.bad)
  try {
    const token = await readToken(sql, q.get('t') ?? '')
    if (!token) return html(400, lang, t.bad)
    if (req.method === 'GET') return html(200, lang, t.ask, t.button)
    await req.body?.cancel()
    if (token.recipient === 0) return html(200, lang, t.test)
    await sql`select plugin_email_campaigns.unsubscribe(${token.user}::uuid, ${token.recipient})`
    return html(200, lang, t.done)
  } catch (e) {
    console.error('email-campaigns unsubscribe:', (e as Error).name)
    return html(500, lang, t.error)
  }
})
