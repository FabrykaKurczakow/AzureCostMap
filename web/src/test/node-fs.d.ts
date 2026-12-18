// The one Node API the tests use: icicleDiff.test.ts reads global.css to check the shipped
// colours. Declared narrowly so @types/node stays out of the program.
declare module 'node:fs' {
  export function readFileSync(path: string, encoding: 'utf8'): string;
}
