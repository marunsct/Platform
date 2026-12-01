// SPDX-License-Identifier: Apache-2.0
// The package is "type": "module"; this says that what is in dist/cjs is CommonJS (and its declarations with it).
import { writeFileSync } from "node:fs";

writeFileSync(new URL("../dist/cjs/package.json", import.meta.url), '{"type": "commonjs"}\n');
