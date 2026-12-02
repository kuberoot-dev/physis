"""Wrap shell commands at unquoted whitespace; execute exactly what is shown."""
import sys
s = sys.argv[1]
quote = None
escaped = False
out = []
column = 2
# Wrap before a shell word if it would exceed the terminal width. Quoted
# expressions remain intact, so their values do not change.
words = []
start = 0
for i, ch in enumerate(s):
    if escaped:
        escaped = False
        continue
    if ch == "\\" and quote != "'":
        escaped = True
    elif ch in "'\"":
        if quote == ch:
            quote = None
        elif quote is None:
            quote = ch
    elif ch == ' ' and quote is None:
        words.append(s[start:i])
        start = i + 1
words.append(s[start:])
for word in words:
    # Newlines are whitespace in jq programs, including inside shell single
    # quotes. Split long pipelines without changing their expressions.
    if "| jq" in s and word.startswith("'") and max(map(len, word.splitlines())) > 110:
        word = word.replace(" | ", " |\n  ")
    if out and column + len(word) + 1 > 116:
        out.append(' \\\n  ')
        column = 2
    elif out:
        out.append(' ')
        column += 1
    out.append(word)
    column += len(word)
print(''.join(out))
