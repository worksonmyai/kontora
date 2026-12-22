# Offline React runtime

Unmodified production UMD builds from `react@18.3.1` and `react-dom@18.3.1`.
Both packages have the same MIT `LICENSE`, also included in generated React pages.
To refresh, run in an empty temporary directory:

```sh
npm pack --ignore-scripts react@18.3.1 react-dom@18.3.1
shasum -a 256 *.tgz
for p in react react-dom; do
  tar -xOf "$p-18.3.1.tgz" "package/umd/$p.production.min.js" > "$p.production.min.js"
  tar -xOf "$p-18.3.1.tgz" package/LICENSE > "$p-LICENSE"
done
cmp react-LICENSE react-dom-LICENSE && cp react-LICENSE LICENSE
```

Tarball SHA-256:

```
8d9bed01a672e7eaf387942d781ad47c6a43089a30a0306060f9fd5ac7870347  react-18.3.1.tgz
031d4427a99f2f3f6cac18bbbf308594a67e4f47d10f4896fdec446505b040e0  react-dom-18.3.1.tgz
```
