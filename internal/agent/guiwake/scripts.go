package guiwake

import (
	"encoding/json"
	"strings"
)

// 页面里执行的脚本。**它们全是这里的常量**：Hub、网页、同意文件都没有任何字段能带脚本；
// 参数（选择器、会话编号、仓库标识、要比较的文字前缀）一律以 JSON 字面量放进 A，作为数据而不是代码；
// 要输入的文字根本不进脚本——走 CDP 的 Input.insertText。
//
// 脚本只「收集事实」（匹配数、属性、文案、是否有草稿），所有判断（状态、证据、该不该发）都在 Go 里做，便于单测。
// 返回值是可 JSON 序列化的对象（returnByValue）。

// scriptPrelude 是每个脚本共用的函数：可见性、文案、折叠空白、提交按钮查找、输入框摘要、输入框查找。
const scriptPrelude = `
const sel=A.sel;
function bad(){for(const k of A.css){try{document.createDocumentFragment().querySelector(sel[k])}catch(e){return k}}return ''}
function vis(el){if(!el||!el.isConnected)return false;const r=el.getBoundingClientRect();if(!(r.width>0&&r.height>0))return false;const cs=getComputedStyle(el);return cs.visibility!=='hidden'&&cs.display!=='none'&&Number(cs.opacity)>0}
function lab(el){return el?(el.getAttribute('aria-label')||''):''}
function norm(s){return String(s||'').replace(/[\u200b\ufeff]/g,'').replace(/\s+/g,' ').trim()}
function disabled(b){return !!(b.disabled||b.getAttribute('aria-disabled')==='true')}
function submitOf(ed){
  const c=ed.closest(sel.composer);let via='composer';let b=c?c.querySelector(sel.submit):null;
  if(!b){via='ancestor';let p=ed.parentElement;for(let i=0;i<8&&p&&!b;i++,p=p.parentElement){b=p.querySelector(sel.submit)}}
  if(!b)return null;
  return {label:lab(b),state:b.getAttribute('data-state')||'',disabled:disabled(b),via:via,el:b};
}
function edInfo(ed){
  const sh=ed.closest(sel.shell);const sb=submitOf(ed);
  return {id:ed.getAttribute(sel.editorIdAttr)||'',shell:sh?(sh.getAttribute(sel.shellIdAttr)||''):'',visible:vis(ed),
    draft:norm(ed.textContent)!=='',ours:!!A.prefix&&norm(ed.textContent).startsWith(A.prefix),
    submit:sb?{label:sb.label,state:sb.state,disabled:sb.disabled,via:sb.via}:null};
}
function findEditor(f){
  const all=Array.from(document.querySelectorAll(sel.editor));
  if(f.by==='conv')return all.filter(function(e){return (e.getAttribute(sel.editorIdAttr)||'')===f.id});
  if(f.by==='new'){const before=new Set(f.before||[]);return all.filter(function(e){const id=e.getAttribute(sel.editorIdAttr)||'';return vis(e)&&(id===''||!before.has(id))})}
  return [];
}
`

const scriptSnapshot = `
const b=bad();if(b)return {error:'selector_invalid',name:b};
const sbs=Array.from(document.querySelectorAll(sel.sidebar));
const side=sbs.length===1?sbs[0]:null;
const rows=[],counts={};
if(side){for(const r of side.querySelectorAll(sel.row)){
  const id=r.getAttribute(sel.rowIdAttr)||'';counts[id]=(counts[id]||0)+1;
  const g=r.closest(sel.repoGroup);const tr=r.matches(sel.rowTrigger)?r:r.querySelector(sel.rowTrigger);const st=r.querySelector(sel.rowState);
  rows.push({id:id,repo:g?(g.getAttribute(sel.repoAttr)||''):'',state:st?lab(st):'',selected:!!(tr&&tr.getAttribute(sel.selectedAttr)===sel.selectedValue),trigger:!!tr});
}}
const repos=[];
if(side){for(const g of side.querySelectorAll(sel.repoGroup)){
  const nb=Array.from(g.querySelectorAll(sel.newAgent));
  repos.push({repo:g.getAttribute(sel.repoAttr)||'',rows:g.querySelectorAll(sel.row).length,newAgents:nb.length,newEnabled:nb.filter(function(x){return !disabled(x)}).length});
}}
const shells=Array.from(document.querySelectorAll(sel.shell)).map(function(s){
  const id=s.getAttribute(sel.shellIdAttr)||'';const bs=s.querySelectorAll(sel.bubble);
  let ls=false;if(A.prefix&&A.conv&&id===A.conv&&bs.length){ls=norm(bs[bs.length-1].textContent).startsWith(A.prefix)}
  return {id:id,visible:vis(s),editors:s.querySelectorAll(sel.editor).length,bubbles:bs.length,lastStarts:ls};
});
const editors=Array.from(document.querySelectorAll(sel.editor)).map(edInfo);
const blockers=Array.from(document.querySelectorAll(sel.blockers)).filter(vis).length;
return {sidebars:sbs.length,rows:rows,repos:repos,shells:shells,editors:editors,blockers:blockers,
  dupIds:Object.keys(counts).filter(function(k){return counts[k]>1})};
`

const scriptPoint = `
const b=bad();if(b)return {ok:false,code:'selector_invalid',name:b};
let el=null,n=0;
if(A.kind==='row'){
  const sbs=document.querySelectorAll(sel.sidebar);if(sbs.length!==1)return {ok:false,code:'selector_missing',name:'sidebar',n:sbs.length};
  const rs=Array.from(sbs[0].querySelectorAll(sel.row)).filter(function(r){return (r.getAttribute(sel.rowIdAttr)||'')===A.id});
  n=rs.length;if(n===0)return {ok:false,code:'no_such_conversation',n:0};if(n>1)return {ok:false,code:'selector_ambiguous',n:n};
  el=rs[0].matches(sel.rowTrigger)?rs[0]:rs[0].querySelector(sel.rowTrigger);if(!el)return {ok:false,code:'selector_missing',name:'rowTrigger',n:0};
}else if(A.kind==='newAgent'){
  const sbs=document.querySelectorAll(sel.sidebar);if(sbs.length!==1)return {ok:false,code:'selector_missing',name:'sidebar',n:sbs.length};
  const gs=Array.from(sbs[0].querySelectorAll(sel.repoGroup)).filter(function(g){return (g.getAttribute(sel.repoAttr)||'').toLowerCase()===A.repo});
  if(gs.length!==1)return {ok:false,code:'repo_not_found',n:gs.length};
  const bs=Array.from(gs[0].querySelectorAll(sel.newAgent));n=bs.length;
  if(n===0)return {ok:false,code:'new_agent_missing',n:0};if(n>1)return {ok:false,code:'new_agent_ambiguous',n:n};
  if(disabled(bs[0]))return {ok:false,code:'new_agent_disabled',n:1};
  el=bs[0];
}else if(A.kind==='submit'){
  const f=findEditor(A.find);n=f.length;if(n!==1)return {ok:false,code:n===0?'shell_not_mounted':'selector_ambiguous',n:n};
  const s=submitOf(f[0]);if(!s)return {ok:false,code:'selector_missing',name:'submit',n:0};el=s.el;
}else return {ok:false,code:'bad_request'};
el.scrollIntoView({block:'nearest',inline:'nearest'});
const r=el.getBoundingClientRect();if(!(r.width>0&&r.height>0))return {ok:false,code:'not_visible',n:n};
const x=r.left+r.width/2,y=r.top+r.height/2;const hit=document.elementFromPoint(x,y);
if(!hit||!(el.contains(hit)||hit.contains(el)))return {ok:false,code:'covered',n:n};
return {ok:true,x:x,y:y,n:n};
`

const scriptFocus = `
const b=bad();if(b)return {ok:false,code:'selector_invalid',name:b};
const f=findEditor(A.find);if(f.length!==1)return {ok:false,n:f.length};
const ed=f[0];if(!vis(ed))return {ok:false,n:1,notVisible:true};
ed.scrollIntoView({block:'nearest'});ed.focus();
try{const rg=document.createRange();rg.selectNodeContents(ed);rg.collapse(false);const s=getSelection();s.removeAllRanges();s.addRange(rg)}catch(e){}
const ae=document.activeElement;return {ok:ae===ed||ed.contains(ae),n:1};
`

const scriptText = `
const f=findEditor(A.find);if(f.length!==1)return {n:f.length};
const ed=f[0];const i=edInfo(ed);return {n:1,text:norm(ed.textContent),draft:i.draft,submit:i.submit,visible:i.visible};
`

const scriptClear = `
const f=findEditor(A.find);if(f.length!==1)return {n:f.length,cleaned:false,reason:'editor'};
const ed=f[0];const cur=norm(ed.textContent);
if(cur==='')return {n:1,cleaned:true,reason:'empty'};
if(!A.ours.startsWith(cur))return {n:1,cleaned:false,reason:'not_ours'};
ed.focus();document.execCommand('selectAll',false,null);document.execCommand('delete',false,null);
return {n:1,cleaned:norm(ed.textContent)===''};
`

// buildExpr 把固定的脚本体与 JSON 参数拼成一个立即执行的表达式。args 经 json.Marshal：键值都是数据，不会被当作代码。
func buildExpr(body string, args map[string]any) (string, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("(function(A){")
	b.WriteString(scriptPrelude)
	b.WriteString(body)
	b.WriteString("})(")
	b.Write(raw)
	b.WriteString(")")
	return b.String(), nil
}
