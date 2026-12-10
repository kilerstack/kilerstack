// The package is "type": "module". The CommonJS build needs its own marker.
import { writeFileSync } from 'node:fs'
writeFileSync(new URL('../dist/cjs/package.json', import.meta.url), '{"type":"commonjs"}\n')
writeFileSync(new URL('../dist/esm/package.json', import.meta.url), '{"type":"module"}\n')
