// Imports from https:, jsr: and npm: and uses each module.
import { camelCase } from 'https://deno.land/x/case@2.2.0/mod.ts'
import { encodeHex } from 'jsr:@std/encoding@1/hex'
import { z } from 'npm:zod@3'

Deno.serve(() => {
  const parsed = z.object({ n: z.number() }).safeParse({ n: 1 })
  return Response.json({
    https: camelCase('hello world'),
    jsr: encodeHex(new TextEncoder().encode('hi')),
    npm: parsed.success,
  })
})
