"""Habr edition of a Russian article in docs/: title without '#', sections '#',
subsections '##', SVG figures rendered to PNG, GIF/PNG copied; every figure
becomes ![alt](img/<file>) with the file placed in <out>/img.
  python3 hack/habr-export.py docs/overview.ru.md ~/Downloads/physis-overview-habr
"""
import os, re, shutil, subprocess, sys
src, out = sys.argv[1], os.path.expanduser(sys.argv[2])
img = os.path.join(out, 'img')
if os.path.isdir(img):
    shutil.rmtree(img)
os.makedirs(img)
lines, code, missing = [], False, []
for i, l in enumerate(open(src, encoding='utf-8').read().split('\n')):
    if l.startswith('```'):
        code = not code
    elif not code:
        if i == 0 and l.startswith('# '):
            l = l[2:]
        elif l.startswith('### '):
            l = '## ' + l[4:]
        elif l.startswith('## '):
            l = '# ' + l[3:]
        def fig(m):
            alt, rel = m.group(1), m.group(2)
            path = os.path.join(os.path.dirname(src), rel)
            name = os.path.basename(rel)
            if not os.path.exists(path):
                missing.append(rel)
            elif name.endswith('.svg'):
                name = name[:-4] + '.png'
                subprocess.run(['rsvg-convert', '-z', '2', '-b', 'white', '-o', os.path.join(img, name), path], check=True)
            else:
                shutil.copy(path, os.path.join(img, name))
            return f'![{alt}](img/{name})'
        l = re.sub(r'!\[([^\]]*)\]\(([^)]+)\)', fig, l)
    lines.append(l)
open(os.path.join(out, 'article-habr.md'), 'w', encoding='utf-8').write('\n'.join(lines))
print(out, 'images:', len(os.listdir(img)), 'missing:', ' '.join(missing) or 'none')
