import React, { useState, useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import { useAppStore } from '../stores/appStore';
// Import only the highlighter core plus the languages actually used, instead
// of the full 900KB grammar bundle. highlightAuto scans whatever is registered
// here, so the common languages below keep both bundle size and scan cost low.
import hljs from 'highlight.js/lib/core';
import javascript from 'highlight.js/lib/languages/javascript';
import typescript from 'highlight.js/lib/languages/typescript';
import python from 'highlight.js/lib/languages/python';
import go from 'highlight.js/lib/languages/go';
import rust from 'highlight.js/lib/languages/rust';
import java from 'highlight.js/lib/languages/java';
import c from 'highlight.js/lib/languages/c';
import cpp from 'highlight.js/lib/languages/cpp';
import bash from 'highlight.js/lib/languages/bash';
import json from 'highlight.js/lib/languages/json';
import yaml from 'highlight.js/lib/languages/yaml';
import css from 'highlight.js/lib/languages/css';
import xml from 'highlight.js/lib/languages/xml';
import sql from 'highlight.js/lib/languages/sql';
import markdown from 'highlight.js/lib/languages/markdown';
import php from 'highlight.js/lib/languages/php';
import ruby from 'highlight.js/lib/languages/ruby';
import dockerfile from 'highlight.js/lib/languages/dockerfile';
import ini from 'highlight.js/lib/languages/ini';
import diff from 'highlight.js/lib/languages/diff';
import powershell from 'highlight.js/lib/languages/powershell';

hljs.registerLanguage('javascript', javascript);
hljs.registerLanguage('typescript', typescript);
hljs.registerLanguage('python', python);
hljs.registerLanguage('go', go);
hljs.registerLanguage('rust', rust);
hljs.registerLanguage('java', java);
hljs.registerLanguage('c', c);
hljs.registerLanguage('cpp', cpp);
hljs.registerLanguage('bash', bash);
hljs.registerLanguage('shell', bash);
hljs.registerLanguage('sh', bash);
hljs.registerLanguage('json', json);
hljs.registerLanguage('yaml', yaml);
hljs.registerLanguage('css', css);
hljs.registerLanguage('xml', xml);
hljs.registerLanguage('html', xml);
hljs.registerLanguage('sql', sql);
hljs.registerLanguage('markdown', markdown);
hljs.registerLanguage('php', php);
hljs.registerLanguage('ruby', ruby);
hljs.registerLanguage('dockerfile', dockerfile);
hljs.registerLanguage('ini', ini);
hljs.registerLanguage('diff', diff);
hljs.registerLanguage('powershell', powershell);

// ── styles ──
const codeBlock: React.CSSProperties = {
  background: 'var(--bg-primary)',
  border: '0.5px solid var(--border-color)',
  borderRadius: 8, padding: '12px 14px', lineHeight: 1.6,
  overflowX: 'auto', fontSize: 12.5,
  fontFamily: 'var(--font-mono)', color: 'var(--text-primary)', margin: 0,
};
const codeHead: React.CSSProperties = {
  display: 'flex', alignItems: 'center', justifyContent: 'space-between',
  padding: '5px 12px', background: 'var(--bg-tertiary)',
  border: '0.5px solid var(--border-color)', borderBottom: 'none',
  borderRadius: '8px 8px 0 0', fontSize: 11, color: 'var(--text-secondary)',
  fontFamily: 'var(--font-mono)', letterSpacing: '0.02em',
};
const icoStyle: React.CSSProperties = {
  background: 'var(--accent-soft)',
  border: '0.5px solid var(--accent-soft)',
  borderRadius: 5, padding: '1px 6px', fontSize: '0.92em',
  fontFamily: 'var(--font-mono)', color: 'var(--accent)',
  whiteSpace: 'pre-wrap', wordBreak: 'break-word',
};
const copyBtn: React.CSSProperties = {
  background: 'transparent', border: '0.5px solid var(--border-color)',
  borderRadius: 5, color: 'var(--text-secondary)', cursor: 'pointer', fontSize: 11, padding: '2px 8px',
};

// ── inline renderer (Supports: **bold**, *italic*, ~~strike~~, `code`,
// [link](url), ![image](url), bare URLs) ──
function renderInline(text: string, keyBase: string): React.ReactNode[] {
  const nodes: React.ReactNode[] = [];
  // Tokenizer: match **bold**, *italic*, ~~strike~~, `code`, [text](url), ![alt](url)
  const re = /(`[^`]+`|\*\*[^*]+\*\*|\*[^*]+\*|_[^_]+_|~~[^~]+~~|!\[[^\]]*\]\([^)]+\)|\[[^\]]+\]\([^)]+\))/g;
  let last = 0, m: RegExpExecArray | null, i = 0;
  while ((m = re.exec(text)) !== null) {
    if (m.index > last) {
      // Split bare URLs in plain text segments
      nodes.push(...linkify(text.slice(last, m.index), keyBase + 'l' + i));
    }
    const tok = m[0];
    if (tok.startsWith('`')) {
      nodes.push(<code key={keyBase + i} style={icoStyle}>{tok.slice(1, -1)}</code>);
    } else if (tok.startsWith('**')) {
      nodes.push(<strong key={keyBase + i}>{tok.slice(2, -2)}</strong>);
    } else if (tok.startsWith('*')) {
      nodes.push(<em key={keyBase + i}>{tok.slice(1, -1)}</em>);
    } else if (tok.startsWith('~~')) {
      nodes.push(<del key={keyBase + i}>{tok.slice(2, -2)}</del>);
    } else if (tok.startsWith('_')) {
      nodes.push(<em key={keyBase + i}>{tok.slice(1, -1)}</em>);
    } else if (tok.startsWith('![')) {
      const im = /!\[([^\]]*)\]\(([^)]+)\)/.exec(tok);
      if (im) {
        const alt = im[1] || '';
        const url = im[2];
        nodes.push(
          <span key={keyBase + i} style={{
            display: 'inline-flex', alignItems: 'center', gap: 4,
            padding: '2px 6px', margin: '2px 0',
            background: 'var(--bg-tertiary)', borderRadius: 4,
            fontSize: 11, color: 'var(--text-muted)',
          }}>
            <span>🖼️</span>
            <a href={safeHref(url)} target="_blank" rel="noopener noreferrer"
              style={{ color: 'var(--accent)', textDecoration: 'none' }}>
              {alt || url}
            </a>
          </span>,
        );
      } else { nodes.push(tok); }
    } else {
      const lm = /\[([^\]]+)\]\(([^)]+)\)/.exec(tok);
      if (lm) {
        nodes.push(
          <a key={keyBase + i} href={safeHref(lm[2])} target="_blank" rel="noopener noreferrer"
            style={{ color: 'var(--accent)', textDecoration: 'underline' }}>
            {lm[1]}
          </a>,
        );
      } else { nodes.push(tok); }
    }
    last = m.index + tok.length; i++;
  }
  if (last < text.length) nodes.push(...linkify(text.slice(last), keyBase + 'z'));
  return nodes;
}

// Bare URL → clickable link
const SAFE_HREF = /^(https?:|mailto:|\/|#)/i;
function safeHref(url: string): string | undefined {
  return SAFE_HREF.test(url) ? url : undefined;
}

function linkify(text: string, key: string): React.ReactNode[] {
  const re = /(https?:\/\/[^\s<>"{}|\\^`\[\]]+)/g;
  const parts: React.ReactNode[] = [];
  let last = 0, m: RegExpExecArray | null, j = 0;
  while ((m = re.exec(text)) !== null) {
    if (m.index > last) parts.push(text.slice(last, m.index));
    parts.push(
      <a key={key + j} href={m[0]} target="_blank" rel="noopener noreferrer"
        style={{ color: 'var(--accent)', textDecoration: 'underline' }}>
        {m[0]}
      </a>,
    );
    last = m.index + m[0].length; j++;
  }
  if (last < text.length) parts.push(text.slice(last));
  return parts;
}

// Diff line colouring: applies green/red/cyan inline styles to unified-diff lines.
function colorizeDiffLines(code: string): React.ReactNode[] {
  const lines = code.split('\n');
  const diffAdd: React.CSSProperties = { color: 'var(--success, #4caf50)' };
  const diffDel: React.CSSProperties = { color: 'var(--error, #f44336)' };
  const diffHunk: React.CSSProperties = { color: 'var(--accent, #2196f3)' };
  const diffHead: React.CSSProperties = { fontWeight: 600 };
  return lines.map((ln, i) => {
    if (ln.startsWith('+++') || ln.startsWith('---')) return <span key={i} style={diffHead}>{ln}</span>;
    if (ln.startsWith('+')) return <span key={i} style={diffAdd}>{ln}</span>;
    if (ln.startsWith('-')) return <span key={i} style={diffDel}>{ln}</span>;
    if (ln.startsWith('@@')) return <span key={i} style={diffHunk}>{ln}</span>;
    return <span key={i}>{ln}</span>;
  }).reduce<React.ReactNode[]>((acc, node, i) => {
    if (i > 0) acc.push('\n');
    acc.push(node);
    return acc;
  }, []);
}

// HTML-escape for the safe plain-text fallback used when we skip expensive
// syntax highlighting on large code blocks.
function escapeHtml(s: string): string {
  return s
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;');
}

// ── code block with syntax highlighting and copy ──
const CodeBlock = React.memo(({ code, lang, streaming }: { code: string; lang: string; streaming?: boolean }) => {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);
  const handleCopy = () => {
    navigator.clipboard.writeText(code).then(() => {
      setCopied(true); setTimeout(() => setCopied(false), 2000);
    }).catch(() => {});
  };

  // Download the snippet as a plain-text file (D3: code-block toolbar parity).
  const handleDownload = () => {
    const ext = lang && lang !== 'text' ? lang.split(' ')[0].toLowerCase() : 'txt';
    const blob = new Blob([code], { type: 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `icode-snippet.${ext}`;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
  };

  // Open the snippet in the OS default editor via the backend (writes a temp
  // file + launches the editor), mirroring the TUI's open-in-editor action.
  const handleOpenInEditor = () => {
    const backendUrl = useAppStore.getState().backendUrl;
    if (!backendUrl) return;
    const ext = lang && lang !== 'text' ? lang.split(' ')[0].toLowerCase() : 'txt';
    fetch(`${backendUrl}/api/codeblock/open`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ filename: `icode-snippet.${ext}`, content: code }),
    }).catch(() => {});
  };

  // Bound the input for pathological sizes: a multi-MB paste shouldn't blow up
  // the DOM or the highlighter. The copy action still uses the full `code`.
  const safeCode = code.length > 300000
    ? code.slice(0, 300000) + '\n\n…(内容过长，已截断显示)'
    : code;

  const highlighted = useMemo(() => {
    // Cap highlight work. Large blocks make hljs.highlightAuto scan every
    // grammar and can freeze the WebView2 UI for seconds — that freeze is the
    // classic "typing / switching conversation hangs" bug. Never run
    // highlightAuto (the slow path); only highlight when a language is given,
    // and skip entirely past the cap (cheap escaped plain text instead).
    const MAX_HL = 50000;
    if (safeCode.length > MAX_HL) {
      return { value: escapeHtml(safeCode), language: lang || '' };
    }
    try {
      if (lang && hljs.getLanguage(lang)) {
        return hljs.highlight(safeCode, { language: lang });
      }
      // highlightAuto scans every grammar and is O(len × langs) — fine for a
      // finished message, but during streaming it runs every frame as text
      // grows, freezing the UI on medium code blocks. Skip it while streaming;
      // the final render (streaming=false) will pick the language up if the
      // model emitted a fenced block with a language tag, or fall back to
      // escaped plain text. Never run highlightAuto mid-stream.
      if (!streaming && safeCode.length < 8000) {
        return hljs.highlightAuto(safeCode);
      }
      return { value: escapeHtml(safeCode), language: '' };
    } catch {
      return { value: escapeHtml(safeCode), language: '' };
    }
  }, [safeCode, lang, streaming]);

  return (
    <div style={{ margin: '8px 0' }}>
      <div style={codeHead}>
        <span>{lang || highlighted.language || 'code'}</span>
        <span style={{ display: 'inline-flex', gap: 6, alignItems: 'center' }}>
          <button onClick={handleOpenInEditor} style={copyBtn} title={t('markdown.openInEditorTitle')}>
            {t('markdown.openInEditor')}
          </button>
          <button onClick={handleDownload} style={copyBtn} title={t('markdown.downloadTitle')}>
            {t('markdown.download')}
          </button>
          <button onClick={handleCopy} style={copyBtn}>{copied ? `✓ ${t('markdown.copied')}` : t('markdown.copy')}</button>
        </span>
      </div>
      <pre style={{ ...codeBlock, borderRadius: lang ? '0 0 6px 6px' : 6 }}>
        {lang === 'diff' ? <code>{colorizeDiffLines(safeCode)}</code> :
          <code dangerouslySetInnerHTML={{ __html: highlighted.value }} />}
      </pre>
    </div>
  );
});

// ── main Markdown component ──
// `streaming` is true while the assistant message is still being generated.
// It disables the expensive highlightAuto path on code blocks so the UI
// doesn't freeze on every token; the final (streaming=false) render will
// pick up highlighting then.
const Markdown = React.memo(({ text, streaming }: { text: string; streaming?: boolean }) => {
  const lines = text.split('\n');
  const blocks: React.ReactNode[] = [];
  let i = 0, key = 0;

  while (i < lines.length) {
    const line = lines[i];
    const trim = line.trim();

    // Fenced code block
    if (trim.startsWith('```')) {
      const code: string[] = [];
      const lang = trim.slice(3).trim();
      i++;
      while (i < lines.length && !lines[i].trim().startsWith('```')) {
        code.push(lines[i]); i++;
      }
      i++; // skip closing ```
      blocks.push(<CodeBlock key={key++} code={code.join('\n')} lang={lang} streaming={streaming} />);
      continue;
    }

    // Table
    if (/^\|.+\|$/.test(trim)) {
      const rows: string[][] = [];
      while (i < lines.length && /^\|.+\|$/.test(lines[i].trim())) {
        rows.push(lines[i].split('|').slice(1, -1).map(c => c.trim()));
        i++;
      }
      // skip separator row (e.g. |---|---|)
      const header = rows[0];
      const sepIdx = rows.findIndex(r => r.every(c => /^:?-{3,}:?$/.test(c)));
      const body = sepIdx >= 0 ? rows.slice(sepIdx + 1) : rows.slice(1);
      if (header && body.length >= 0) {
        blocks.push(
          <div key={key++} style={{ overflowX: 'auto', margin: '8px 0' }}>
            <table style={{ width: '100%', borderCollapse: 'collapse', fontSize: 12 }}>
              <thead>
                <tr style={{ borderBottom: '2px solid var(--border-color)' }}>
                  {header.map((c, ci) => (
                    <th key={ci} style={{ padding: '6px 10px', textAlign: 'left', color: 'var(--text-primary)', fontWeight: 600 }}>
                      {renderInline(c, 'th' + key + ci)}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {body.map((row, ri) => (
                  <tr key={ri} style={{ borderBottom: '1px solid var(--border-color)' }}>
                    {row.map((c, ci) => (
                      <td key={ci} style={{ padding: '4px 10px', color: 'var(--text-secondary)' }}>
                        {renderInline(c, 'td' + key + ri + ci)}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>,
        );
      }
      continue;
    }

    // Horizontal rule
    if (/^(-{3,}|\*{3,}|_{3,})$/.test(trim)) {
      blocks.push(<hr key={key++} style={{ border: 'none', borderTop: '1px solid var(--border-color)', margin: '12px 0' }} />);
      i++; continue;
    }

    // Blockquote
    if (/^>\s/.test(line)) {
      const qlines: string[] = [];
      while (i < lines.length && /^>\s/.test(lines[i])) {
        qlines.push(lines[i].replace(/^>\s?/, ''));
        i++;
      }
      blocks.push(
        <div key={key++} style={{
          borderLeft: '3px solid var(--accent)', padding: '6px 12px', margin: '6px 0',
          background: 'var(--bg-tertiary)', borderRadius: '0 6px 6px 0',
          color: 'var(--text-secondary)', fontSize: 12,
        }}>
          {qlines.map((q, idx) => <div key={idx}>{renderInline(q, 'bq' + key + idx)}</div>)}
        </div>,
      );
      continue;
    }

    // Heading (h1-h6) — tiered visual hierarchy matching the TUI: h1 keeps
    // the underline, h2 gains an accent side-bar, deeper levels stay plain.
    const h = /^(#{1,6})\s+(.*)$/.exec(line);
    if (h) {
      const lv = h[1].length;
      const sizes = [18, 16, 14, 13, 12, 11];
      const weights = [700, 600, 600, 500, 500, 500];
      blocks.push(
        <div key={key++} style={{
          fontSize: sizes[lv - 1], fontWeight: weights[lv - 1],
          margin: '10px 0 4px', color: 'var(--text-primary)',
          borderBottom: lv === 1 ? '1px solid var(--border-color)' : undefined,
          paddingBottom: lv === 1 ? 4 : 0,
          borderLeft: lv === 2 ? '3px solid var(--accent)' : undefined,
          paddingLeft: lv === 2 ? 8 : 0,
        }}>
          {renderInline(h[2], 'h' + key)}
        </div>,
      );
      i++; continue;
    }

    // Lists — unified nested handling (Claude Code parity). A leading 2-space
    // (or tab) indent marks a deeper level; tasks participate in nesting like
    // any other bullet. Without this, indented sub-items fell through to the
    // paragraph collector and rendered as plain text.
    const isTask = /^[-*]\s+\[([ xX])\]\s+(.*)$/.exec(line);
    const isUl = /^[-*+]\s+(.*)$/.exec(line);
    const isOl = /^\d+[.)]\s+(.*)$/.exec(line);
    if (isTask || isUl || isOl) {
      const indentLevel = (s: string): number => {
        const m = /^[ \t]*/.exec(s)![0];
        let n = 0;
        for (const ch of m) n += ch === '\t' ? 2 : 1;
        return Math.floor(n / 2);
      };
      interface FlatItem { level: number; kind: 'ul' | 'ol'; node: React.ReactNode }
      const flat: FlatItem[] = [];
      while (i < lines.length) {
        const ln = lines[i];
        const tk = /^[-*]\s+\[([ xX])\]\s+(.*)$/.exec(ln);
        const um = /^([-*+])\s+(.*)$/.exec(ln);
        const om = /^(\d+)[.)]\s+(.*)$/.exec(ln);
        if (!tk && !um && !om) break;
        const lvl = indentLevel(ln);
        if (tk) {
          const checked = tk[1] !== ' ';
          flat.push({
            level: lvl, kind: 'ul',
            node: (
              <span style={{ display: 'inline-flex', alignItems: 'flex-start', gap: 8 }}>
                <span style={{
                  display: 'inline-flex', alignItems: 'center', justifyContent: 'center',
                  width: 15, height: 15, borderRadius: 4, flexShrink: 0, marginTop: 2,
                  border: checked ? '1px solid var(--success)' : '1px solid var(--border-color)',
                  background: checked ? 'var(--success)' : 'transparent',
                  color: checked ? '#fff' : 'transparent', fontSize: 10,
                }}>
                  {checked ? '✓' : ''}
                </span>
                <span style={{
                  textDecoration: checked ? 'line-through' : 'none',
                  color: checked ? 'var(--text-muted)' : 'var(--text-secondary)',
                }}>{renderInline(tk[2], 'tl' + key + i)}</span>
              </span>
            ),
          });
        } else if (um) {
          flat.push({ level: lvl, kind: 'ul', node: renderInline(um[2], 'ul' + key + i) });
        } else {
          flat.push({ level: lvl, kind: 'ol', node: renderInline(om![2], 'ol' + key + i) });
        }
        i++;
      }
      // Assemble the flat items into nested <ul>/<ol> trees.
      const build = (start: number, level: number): [React.ReactNode, number] => {
        const kind: 'ul' | 'ol' = flat[start].kind;
        const children: React.ReactNode[] = [];
        let j = start;
        while (j < flat.length && flat[j].level >= level) {
          if (flat[j].level > level) {
            const [sub, nj] = build(j, flat[j].level);
            children.push(sub); j = nj; continue;
          }
          children.push(<li key={'li' + key + j} style={{ marginBottom: 2 }}>{flat[j].node}</li>);
          j++;
        }
        const el: React.ReactNode = kind === 'ol'
          ? <ol key={'L' + key + start} style={{ margin: '2px 0 2px 18px', padding: 0 }}>{children}</ol>
          : <ul key={'L' + key + start} style={{ margin: '2px 0 2px 18px', padding: 0, listStyleType: 'disc' }}>{children}</ul>;
        return [el, j];
      };
      blocks.push(build(0, flat[0].level)[0]);
      continue;
    }

    // Blank line
    if (trim === '') { i++; continue; }

    // Paragraph: collect consecutive non-special lines
    const para: string[] = [];
    while (i < lines.length && lines[i].trim() !== '' &&
      !lines[i].trim().startsWith('```') &&
      !/^(-{3,}|\*{3,}|_{3,})$/.test(lines[i].trim()) &&
      !/^>\s/.test(lines[i]) &&
      !/^(#{1,6})\s+/.test(lines[i]) &&
      !/^[-*+]\s+/.test(lines[i]) &&        // top-level bullet…
      !/^\s+[-*+]\s+/.test(lines[i]) &&     // …and nested bullets stay in lists
      !/^\d+[.)]\s+/.test(lines[i]) &&
      !/^\s+\d+[.)]\s+/.test(lines[i]) &&
      !/^\|.+\|$/.test(lines[i].trim())
    ) {
      para.push(lines[i]); i++;
    }
    blocks.push(<div key={key++} style={{ margin: '4px 0' }}>{renderInline(para.join(' '), 'p' + key)}</div>);
  }

  return <div style={{ fontSize: 13, lineHeight: 1.7 }}>{blocks}</div>;
});

export default Markdown;
