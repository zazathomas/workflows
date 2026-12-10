import {readdirSync, readFileSync, statSync, writeFileSync} from 'node:fs';
import {extname, join} from 'node:path';
import {fileURLToPath, URL} from 'node:url';
import {brotliCompressSync, constants, gzipSync} from 'node:zlib';

const DIST_DIR = fileURLToPath(new URL('../dist/app', import.meta.url));
const COMPRESSIBLE = new Set(['.js', '.css', '.json', '.svg', '.html', '.txt']);
const MIN_BYTES = 1024;

function walk(dir) {
    let entries;
    try {
        entries = readdirSync(dir);
    } catch {
        return;
    }
    for (const name of entries) {
        const full = join(dir, name);
        const st = statSync(full);
        if (st.isDirectory()) {
            walk(full);
            continue;
        }
        if (st.size < MIN_BYTES || !COMPRESSIBLE.has(extname(name))) {
            continue;
        }
        const raw = readFileSync(full);
        const gz = gzipSync(raw, {level: 9});
        if (gz.length < raw.length) {
            writeFileSync(full + '.gz', gz);
        }
        const br = brotliCompressSync(raw, {
            params: {
                [constants.BROTLI_PARAM_QUALITY]: 6,
                [constants.BROTLI_PARAM_SIZE_HINT]: raw.length
            }
        });
        if (br.length < raw.length) {
            writeFileSync(full + '.br', br);
        }
    }
}

walk(DIST_DIR);
