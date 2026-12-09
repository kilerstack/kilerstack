// What a function may do: network yes; files, subprocesses no.
Deno.serve(async () => {
  const out: Record<string, string> = {}
  const t = async (name: string, f: () => Promise<unknown>) => {
    try { await f(); out[name] = 'allowed' } catch (e) { out[name] = (e as Error).name }
  }
  await t('read_etc', () => Deno.readTextFile('/etc/hostname'))
  await t('write_tmp', () => Deno.writeTextFile('/tmp/e2e-fn-write', 'x'))
  await t('run', () => new Deno.Command('/bin/echo', { args: ['hi'] }).output())
  await t('own_dir', () => Deno.readTextFile(new URL('../envs/index.ts', import.meta.url)))
  await t('listen', async () => { const l = Deno.listen({ port: 0, hostname: '127.0.0.1' }); l.close() })
  return Response.json(out)
})
