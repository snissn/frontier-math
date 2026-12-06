# Frontier AI Lab Formal Math Atlas (`math.treedb.dev`)

Zero-server, instant browser search and scholarly atlas across frontier AI lab formal-math papers and manuscripts, powered by **TreeDB `TreeDB/readonly` WebAssembly (`~5.1 MiB` raw / `~1.4 MiB` gzip)** + **OPFS lazy HTTP `206 Range` caching**.

## Indexed Frontier AI Lab Sources (`repos.json`)

- **Google DeepMind** — [`google-deepmind/formal-papers`](https://github.com/google-deepmind/formal-papers) (`PaperLib/`) + all 43 `google-deepmind/formal-papers-*` era repositories (`pre1500`–`2026`)
- **OpenAI** — [`openai/math`](https://github.com/openai/math) (736 manuscripts / 376 result families from `CONTENTS.md` with PDF links & abstracts + `lean/` Lean 4 formalizations)
- **Anthropic** — [`anthropics/formal-math`](https://github.com/anthropics/formal-math) (`3sum-apsp`, `eth`, `isp-hilbert-spaces`, `lattices`, `vp-vnp`, `zeta23`)
- **Axiom** — [`AxiomMath`](https://github.com/AxiomMath) (auto-discovered Lean 4 & TeX formal-math paper repositories: `CFSG`, `Stacks`, `erh-totally-real`, `Weil`, `Mordell`, `RamanujanPetersson`, `PrimeGapsLib`, etc.)
