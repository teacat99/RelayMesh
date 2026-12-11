import{r as C,w as j,g as on,o as an,s as Pe,c as R,a as ln,u as p,d as I,t as ae,b as O,e as E,f as M,h as A,i as to,j as re,k as Oe,l as N,m as rn,n as W,p as G,q as Q,v as q,x as no,y as sn,z as gt,C as oo,A as ao,B as lo,D as Ne,E as We,F as kt,G as Ft,H as Ie,I as cn,T as ro,J as ee,K as dn,L as wt,M as un,N as io,O as pn,P as so,Q as co,R as uo,S as po,U as fo,V as fn,W as yo,X as ho,Y as yn}from"./vendor-vue-D5vLwzVs.js";const vo=["top","right","bottom","left"],ye=Math.min,ie=Math.max,Ue=Math.round,$e=Math.floor,se=e=>({x:e,y:e}),mo={left:"right",right:"left",bottom:"top",top:"bottom"};function hn(e,t,n){return ie(e,ye(t,n))}function ce(e,t){return typeof e=="function"?e(t):e}function he(e){return e.split("-")[0]}function De(e){return e.split("-")[1]}function xt(e){return e==="x"?"y":"x"}function bt(e){return e==="y"?"height":"width"}function te(e){const t=e[0];return t==="t"||t==="b"?"y":"x"}function Mt(e){return xt(te(e))}function go(e,t,n){n===void 0&&(n=!1);const o=De(e),a=Mt(e),l=bt(a);let i=a==="x"?o===(n?"end":"start")?"right":"left":o==="start"?"bottom":"top";return t.reference[l]>t.floating[l]&&(i=Ke(i)),[i,Ke(i)]}function ko(e){const t=Ke(e);return[ut(e),t,ut(t)]}function ut(e){return e.includes("start")?e.replace("start","end"):e.replace("end","start")}const Ht=["left","right"],Vt=["right","left"],wo=["top","bottom"],xo=["bottom","top"];function bo(e,t,n){switch(e){case"top":case"bottom":return n?t?Vt:Ht:t?Ht:Vt;case"left":case"right":return t?wo:xo;default:return[]}}function Mo(e,t,n,o){const a=De(e);let l=bo(he(e),n==="start",o);return a&&(l=l.map(i=>i+"-"+a),t&&(l=l.concat(l.map(ut)))),l}function Ke(e){const t=he(e);return mo[t]+e.slice(t.length)}function Co(e){var t,n,o,a;return{top:(t=e.top)!=null?t:0,right:(n=e.right)!=null?n:0,bottom:(o=e.bottom)!=null?o:0,left:(a=e.left)!=null?a:0}}function vn(e){return typeof e!="number"?Co(e):{top:e,right:e,bottom:e,left:e}}function Xe(e){const{x:t,y:n,width:o,height:a}=e;return{width:o,height:a,top:n,left:t,right:t+o,bottom:n+a,x:t,y:n}}function jt(e,t,n){let{reference:o,floating:a}=e;const l=te(t),i=Mt(t),r=bt(i),s=he(t),d=l==="y",u=o.x+o.width/2-a.width/2,c=o.y+o.height/2-a.height/2,h=o[r]/2-a[r]/2;let y;switch(s){case"top":y={x:u,y:o.y-a.height};break;case"bottom":y={x:u,y:o.y+o.height};break;case"right":y={x:o.x+o.width,y:c};break;case"left":y={x:o.x-a.width,y:c};break;default:y={x:o.x,y:o.y}}const v=De(t);return v&&(y[i]+=h*(v==="end"?1:-1)*(n&&d?-1:1)),y}async function Oo(e,t){var n;t===void 0&&(t={});const{x:o,y:a,platform:l,rects:i,elements:r,strategy:s}=e,{boundary:d="clippingAncestors",rootBoundary:u="viewport",elementContext:c="floating",altBoundary:h=!1,padding:y=0}=ce(t,e),v=vn(y),m=r[h?c==="floating"?"reference":"floating":c],k=Xe(await l.getClippingRect({element:(n=await(l.isElement==null?void 0:l.isElement(m)))==null||n?m:m.contextElement||await(l.getDocumentElement==null?void 0:l.getDocumentElement(r.floating)),boundary:d,rootBoundary:u,strategy:s})),x=c==="floating"?{x:o,y:a,width:i.floating.width,height:i.floating.height}:i.reference,b=await(l.getOffsetParent==null?void 0:l.getOffsetParent(r.floating)),P=await(l.isElement==null?void 0:l.isElement(b))&&await(l.getScale==null?void 0:l.getScale(b))||{x:1,y:1},D=Xe(l.convertOffsetParentRelativeRectToViewportRelativeRect?await l.convertOffsetParentRelativeRectToViewportRelativeRect({elements:r,rect:x,offsetParent:b,strategy:s}):x);return{top:(k.top-D.top+v.top)/P.y,bottom:(D.bottom-k.bottom+v.bottom)/P.y,left:(k.left-D.left+v.left)/P.x,right:(D.right-k.right+v.right)/P.x}}const Io=50,Ao=async(e,t,n)=>{const{placement:o="bottom",strategy:a="absolute",middleware:l=[],platform:i}=n,r=i.detectOverflow?i:{...i,detectOverflow:Oo},s=await(i.isRTL==null?void 0:i.isRTL(t));let d=await i.getElementRects({reference:e,floating:t,strategy:a}),{x:u,y:c}=jt(d,o,s),h=o,y=0;const v={};for(let w=0;w<l.length;w++){const m=l[w];if(!m)continue;const{name:k,fn:x}=m,{x:b,y:P,data:D,reset:_}=await x({x:u,y:c,initialPlacement:o,placement:h,strategy:a,middlewareData:v,rects:d,platform:r,elements:{reference:e,floating:t}});u=b??u,c=P??c,v[k]={...v[k],...D},_&&y<Io&&(y++,typeof _=="object"&&(_.placement&&(h=_.placement),_.rects&&(d=_.rects===!0?await i.getElementRects({reference:e,floating:t,strategy:a}):_.rects),{x:u,y:c}=jt(d,h,s)),w=-1)}return{x:u,y:c,placement:h,strategy:a,middlewareData:v}},Po=e=>({name:"arrow",options:e,async fn(t){const{x:n,y:o,placement:a,rects:l,platform:i,elements:r,middlewareData:s}=t,{element:d,padding:u=0}=ce(e,t)||{};if(d==null)return{};const c=vn(u),h={x:n,y:o},y=Mt(a),v=bt(y),w=await i.getDimensions(d),m=y==="y",k=m?"top":"left",x=m?"bottom":"right",b=m?"clientHeight":"clientWidth",P=l.reference[v]+l.reference[y]-h[y]-l.floating[v],D=h[y]-l.reference[y],_=await(i.getOffsetParent==null?void 0:i.getOffsetParent(d));let B=_?_[b]:0;(!B||!await(i.isElement==null?void 0:i.isElement(_)))&&(B=r.floating[b]||l.floating[v]);const z=P/2-D/2,V=B/2-w[v]/2-1,g=ye(c[k],V),S=ye(c[x],V),L=B-w[v]-S,F=B/2-w[v]/2+z,$=hn(g,F,L),Y=!s.arrow&&De(a)!=null&&F!==$&&l.reference[v]/2-(F<g?g:S)-w[v]/2<0,U=Y?F<g?F-g:F-L:0;return{[y]:h[y]+U,data:{[y]:$,centerOffset:F-$-U,...Y&&{alignmentOffset:U}},reset:Y}}}),Eo=function(e){return e===void 0&&(e={}),{name:"flip",options:e,async fn(t){var n,o;const{placement:a,middlewareData:l,rects:i,initialPlacement:r,platform:s,elements:d}=t,{mainAxis:u=!0,crossAxis:c=!0,fallbackPlacements:h,fallbackStrategy:y="bestFit",fallbackAxisSideDirection:v="none",flipAlignment:w=!0,...m}=ce(e,t);if((n=l.arrow)!=null&&n.alignmentOffset)return{};const k=he(a),x=te(r),b=he(r)===r,P=await(s.isRTL==null?void 0:s.isRTL(d.floating)),D=h||(b||!w?[Ke(r)]:ko(r)),_=v!=="none";!h&&_&&D.push(...Mo(r,w,v,P));const B=[r,...D],z=await s.detectOverflow(t,m),V=[];let g=((o=l.flip)==null?void 0:o.overflows)||[];if(u&&V.push(z[k]),c){const $=go(a,i,P);V.push(z[$[0]],z[$[1]])}if(g=[...g,{placement:a,overflows:V}],!V.every($=>$<=0)){var S,L;const $=(((S=l.flip)==null?void 0:S.index)||0)+1,Y=B[$];if(Y&&(!(c==="alignment"?x!==te(Y):!1)||g.every(J=>te(J.placement)===x?J.overflows[0]>0:!0)))return{data:{index:$,overflows:g},reset:{placement:Y}};let U=(L=g.filter(we=>we.overflows[0]<=0).sort((we,J)=>we.overflows[1]-J.overflows[1])[0])==null?void 0:L.placement;if(!U)switch(y){case"bestFit":{var F;const we=(F=g.filter(J=>{if(_){const pe=te(J.placement);return pe===x||pe==="y"}return!0}).map(J=>[J.placement,J.overflows.filter(pe=>pe>0).reduce((pe,eo)=>pe+eo,0)]).sort((J,pe)=>J[1]-pe[1])[0])==null?void 0:F[0];we&&(U=we);break}case"initialPlacement":U=r;break}if(a!==U)return{reset:{placement:U}}}return{}}}};function Nt(e,t){return{top:e.top-t.height,right:e.right-t.width,bottom:e.bottom-t.height,left:e.left-t.width}}function Wt(e){return vo.some(t=>e[t]>=0)}const Bo=function(e){return e===void 0&&(e={}),{name:"hide",options:e,async fn(t){const{rects:n,platform:o}=t,{strategy:a="referenceHidden",...l}=ce(e,t);switch(a){case"referenceHidden":{const i=await o.detectOverflow(t,{...l,elementContext:"reference"}),r=Nt(i,n.reference);return{data:{referenceHiddenOffsets:r,referenceHidden:Wt(r)}}}case"escaped":{const i=await o.detectOverflow(t,{...l,altBoundary:!0}),r=Nt(i,n.floating);return{data:{escapedOffsets:r,escaped:Wt(r)}}}default:return{}}}}},mn=new Set(["left","top"]);async function So(e,t){const{placement:n,platform:o,elements:a}=e,l=await(o.isRTL==null?void 0:o.isRTL(a.floating)),i=he(n),r=De(n),s=te(n)==="y",d=mn.has(i)?-1:1,u=l&&s?-1:1,c=ce(t,e);let{mainAxis:h,crossAxis:y,alignmentAxis:v}=typeof c=="number"?{mainAxis:c,crossAxis:0,alignmentAxis:null}:{mainAxis:c.mainAxis||0,crossAxis:c.crossAxis||0,alignmentAxis:c.alignmentAxis};return r&&typeof v=="number"&&(y=r==="end"?v*-1:v),s?{x:y*u,y:h*d}:{x:h*d,y:y*u}}const Do=function(e){return e===void 0&&(e=0),{name:"offset",options:e,async fn(t){var n,o;const{x:a,y:l,placement:i,middlewareData:r}=t,s=await So(t,e);return i===((n=r.offset)==null?void 0:n.placement)&&(o=r.arrow)!=null&&o.alignmentOffset?{}:{x:a+s.x,y:l+s.y,data:{...s,placement:i}}}}},_o=function(e){return e===void 0&&(e={}),{name:"shift",options:e,async fn(t){const{x:n,y:o,placement:a,platform:l}=t,{mainAxis:i=!0,crossAxis:r=!1,limiter:s={fn:x=>{let{x:b,y:P}=x;return{x:b,y:P}}},...d}=ce(e,t),u={x:n,y:o},c=await l.detectOverflow(t,d),h=te(a),y=xt(h);let v=u[y],w=u[h];const m=(x,b)=>hn(b+c[x==="y"?"top":"left"],b,b-c[x==="y"?"bottom":"right"]);i&&(v=m(y,v)),r&&(w=m(h,w));const k=s.fn({...t,[y]:v,[h]:w});return{...k,data:{x:k.x-n,y:k.y-o,enabled:{[y]:i,[h]:r}}}}}},Ro=function(e){return e===void 0&&(e={}),{options:e,fn(t){var n,o;const{x:a,y:l,placement:i,rects:r,middlewareData:s}=t,{offset:d=0,mainAxis:u=!0,crossAxis:c=!0}=ce(e,t),h={x:a,y:l},y=te(i),v=xt(y);let w=h[v],m=h[y];const k=ce(d,t),x=typeof k=="number"?{mainAxis:k,crossAxis:0}:{mainAxis:(n=k.mainAxis)!=null?n:0,crossAxis:(o=k.crossAxis)!=null?o:0};if(u){const D=v==="y"?"height":"width",_=r.reference[v]-r.floating[D]+x.mainAxis,B=r.reference[v]+r.reference[D]-x.mainAxis;w<_?w=_:w>B&&(w=B)}if(c){var b,P;const D=v==="y"?"width":"height",_=mn.has(he(i)),B=r.reference[y]-r.floating[D]+(_&&((b=s.offset)==null?void 0:b[y])||0)+(_?0:x.crossAxis),z=r.reference[y]+r.reference[D]+(_?0:((P=s.offset)==null?void 0:P[y])||0)-(_?x.crossAxis:0);m<B?m=B:m>z&&(m=z)}return{[v]:w,[y]:m}}}},Lo=function(e){return e===void 0&&(e={}),{name:"size",options:e,async fn(t){const{placement:n,rects:o,platform:a,elements:l}=t,{apply:i=()=>{},...r}=ce(e,t),s=await a.detectOverflow(t,r),d=he(n),u=De(n),c=te(n)==="y",{width:h,height:y}=o.floating;let v,w;d==="top"||d==="bottom"?(v=d,w=u===(await(a.isRTL==null?void 0:a.isRTL(l.floating))?"start":"end")?"left":"right"):(w=d,v=u==="end"?"top":"bottom");const m=y-s.top-s.bottom,k=h-s.left-s.right,x=ye(y-s[v],m),b=ye(h-s[w],k),P=t.middlewareData.shift,D=!P;let _=x,B=b;P!=null&&P.enabled.x&&(B=k),P!=null&&P.enabled.y&&(_=m),D&&!u&&(c?B=h-2*ie(s.left,s.right):_=y-2*ie(s.top,s.bottom)),await i({...t,availableWidth:B,availableHeight:_});const z=await a.getDimensions(l.floating);return h!==z.width||y!==z.height?{reset:{rects:!0}}:{}}}};function Ze(){return typeof window<"u"}function Ae(e){return Ct(e)?(e.nodeName||"").toLowerCase():"#document"}function K(e){var t;return(e==null||(t=e.ownerDocument)==null?void 0:t.defaultView)||window}function de(e){var t;return(t=(Ct(e)?e.ownerDocument:e.document)||window.document)==null?void 0:t.documentElement}function Ct(e){return Ze()?e instanceof Node||e instanceof K(e).Node:!1}function ne(e){return Ze()?e instanceof Element||e instanceof K(e).Element:!1}function ve(e){return Ze()?e instanceof HTMLElement||e instanceof K(e).HTMLElement:!1}function Ut(e){return!Ze()||typeof ShadowRoot>"u"?!1:e instanceof ShadowRoot||e instanceof K(e).ShadowRoot}function Ye(e){const{overflow:t,overflowX:n,overflowY:o,display:a}=oe(e);return/auto|scroll|overlay|hidden|clip/.test(t+o+n)&&a!=="inline"&&a!=="contents"}function To(e){return/^(table|td|th)$/.test(Ae(e))}function Qe(e){try{if(e.matches(":popover-open"))return!0}catch{}try{return e.matches(":modal")}catch{return!1}}const zo=/transform|translate|scale|rotate|perspective|filter/,qo=/paint|layout|strict|content/,xe=e=>!!e&&e!=="none";let at;function Ot(e){const t=ne(e)?oe(e):e;return xe(t.transform)||xe(t.translate)||xe(t.scale)||xe(t.rotate)||xe(t.perspective)||!It()&&(xe(t.backdropFilter)||xe(t.filter))||zo.test(t.willChange||"")||qo.test(t.contain||"")}function $o(e){let t=Me(e);for(;ve(t)&&!Le(t);){if(Ot(t))return t;if(Qe(t))return null;t=Me(t)}return null}function It(){return at==null&&(at=typeof CSS<"u"&&CSS.supports&&CSS.supports("-webkit-backdrop-filter","none")),at}function Le(e){return/^(html|body|#document)$/.test(Ae(e))}function oe(e){return K(e).getComputedStyle(e)}function Je(e){return ne(e)?{scrollLeft:e.scrollLeft,scrollTop:e.scrollTop}:{scrollLeft:e.scrollX,scrollTop:e.scrollY}}function Me(e){if(Ae(e)==="html")return e;const t=e.assignedSlot||e.parentNode||Ut(e)&&e.host||de(e);return Ut(t)?t.host:t}function gn(e){const t=Me(e);return Le(t)?(e.ownerDocument||e).body:ve(t)&&Ye(t)?t:gn(t)}function Te(e,t,n){var o;t===void 0&&(t=[]),n===void 0&&(n=!0);const a=gn(e),l=a===((o=e.ownerDocument)==null?void 0:o.body),i=K(a);if(l){const r=pt(i);return t.concat(i,i.visualViewport||[],Ye(a)?a:[],r&&n?Te(r):[])}else return t.concat(a,Te(a,[],n))}function pt(e){return e.parent&&Object.getPrototypeOf(e.parent)?e.frameElement:null}function kn(e){const t=oe(e);let n=parseFloat(t.width)||0,o=parseFloat(t.height)||0;const a=ve(e),l=a?e.offsetWidth:n,i=a?e.offsetHeight:o,r=Ue(n)!==l||Ue(o)!==i;return r&&(n=l,o=i),{width:n,height:o,$:r}}function At(e){return ne(e)?e:e.contextElement}function Se(e){const t=At(e);if(!ve(t))return se(1);const n=t.getBoundingClientRect(),{width:o,height:a,$:l}=kn(t);let i=(l?Ue(n.width):n.width)/o,r=(l?Ue(n.height):n.height)/a;return(!i||!Number.isFinite(i))&&(i=1),(!r||!Number.isFinite(r))&&(r=1),{x:i,y:r}}const Fo=se(0);function wn(e){const t=K(e);return!It()||!t.visualViewport?Fo:{x:t.visualViewport.offsetLeft,y:t.visualViewport.offsetTop}}function Ho(e,t,n){return t===void 0&&(t=!1),!!n&&t&&n===K(e)}function Ce(e,t,n,o){t===void 0&&(t=!1),n===void 0&&(n=!1);const a=e.getBoundingClientRect(),l=At(e);let i=se(1);t&&(o?ne(o)&&(i=Se(o)):i=Se(e));const r=Ho(l,n,o)?wn(l):se(0);let s=(a.left+r.x)/i.x,d=(a.top+r.y)/i.y,u=a.width/i.x,c=a.height/i.y;if(l&&o){const h=K(l),y=ne(o)?K(o):o;let v=h,w=pt(v);for(;w&&y!==v;){const m=Se(w),k=w.getBoundingClientRect(),x=oe(w),b=k.left+(w.clientLeft+parseFloat(x.paddingLeft))*m.x,P=k.top+(w.clientTop+parseFloat(x.paddingTop))*m.y;s*=m.x,d*=m.y,u*=m.x,c*=m.y,s+=b,d+=P,v=K(w),w=pt(v)}}return Xe({width:u,height:c,x:s,y:d})}function et(e,t){const n=Je(e).scrollLeft;return t?t.left+n:Ce(de(e)).left+n}function xn(e,t){const n=e.getBoundingClientRect(),o=n.left+t.scrollLeft-et(e,n),a=n.top+t.scrollTop;return{x:o,y:a}}function Vo(e){let{elements:t,rect:n,offsetParent:o,strategy:a}=e;const l=a==="fixed",i=de(o),r=t?Qe(t.floating):!1;if(o===i||r&&l)return n;let s={scrollLeft:0,scrollTop:0},d=se(1);const u=se(0),c=ve(o);if((c||!l)&&((Ae(o)!=="body"||Ye(i))&&(s=Je(o)),c)){const y=Ce(o);d=Se(o),u.x=y.x+o.clientLeft,u.y=y.y+o.clientTop}const h=i&&!c&&!l?xn(i,s):se(0);return{width:n.width*d.x,height:n.height*d.y,x:n.x*d.x-s.scrollLeft*d.x+u.x+h.x,y:n.y*d.y-s.scrollTop*d.y+u.y+h.y}}function jo(e){return e.getClientRects?Array.from(e.getClientRects()):[]}function No(e){const t=Je(e),n=e.ownerDocument.body,o=ie(e.scrollWidth,e.clientWidth,n.scrollWidth,n.clientWidth),a=ie(e.scrollHeight,e.clientHeight,n.scrollHeight,n.clientHeight);let l=-t.scrollLeft+et(e);const i=-t.scrollTop;return oe(n).direction==="rtl"&&(l+=ie(e.clientWidth,n.clientWidth)-o),{width:o,height:a,x:l,y:i}}const Wo=25;function Uo(e,t,n){n===void 0&&(n="viewport");const o=n==="layoutViewport",a=K(e),l=de(e),i=a.visualViewport;let r=l.clientWidth,s=l.clientHeight,d=0,u=0;if(i){const h=!It()||t==="fixed";o?h||(d=-i.offsetLeft,u=-i.offsetTop):(r=i.width,s=i.height,h&&(d=i.offsetLeft,u=i.offsetTop))}if(et(l)<=0){const h=l.ownerDocument,y=h.body,v=getComputedStyle(y),w=h.compatMode==="CSS1Compat"&&parseFloat(v.marginLeft)+parseFloat(v.marginRight)||0,m=Math.abs(l.clientWidth-y.clientWidth-w),k=getComputedStyle(l).scrollbarGutter==="stable both-edges"?m/2:m;k<=Wo&&(r-=k)}return{width:r,height:s,x:d,y:u}}function Ko(e,t){const n=Ce(e,!0,t==="fixed"),o=n.top+e.clientTop,a=n.left+e.clientLeft,l=Se(e),i=e.clientWidth*l.x,r=e.clientHeight*l.y,s=a*l.x,d=o*l.y;return{width:i,height:r,x:s,y:d}}function Kt(e,t,n){let o;if(t==="viewport"||t==="layoutViewport")o=Uo(e,n,t);else if(t==="document")o=No(de(e));else if(ne(t))o=Ko(t,n);else{const a=wn(e);o={x:t.x-a.x,y:t.y-a.y,width:t.width,height:t.height}}return Xe(o)}function Xo(e,t){const n=t.get(e);if(n)return n;let o=Te(e,[],!1).filter(r=>ne(r)&&Ae(r)!=="body"),a=null;const l=oe(e).position==="fixed";let i=l?Me(e):e;for(;ne(i)&&!Le(i);){const r=oe(i),s=Ot(i),d=a?a.position:l?"fixed":"";!s&&(d==="fixed"||d==="absolute"&&r.position==="static")?o=o.filter(c=>c!==i):a=r,i=Me(i)}return t.set(e,o),o}function Go(e){let{element:t,boundary:n,rootBoundary:o,strategy:a}=e;const i=[...n==="clippingAncestors"?Qe(t)?[]:Xo(t,this._c):[].concat(n),o],r=Kt(t,i[0],a);let s=r.top,d=r.right,u=r.bottom,c=r.left;for(let h=1;h<i.length;h++){const y=Kt(t,i[h],a);s=ie(y.top,s),d=ye(y.right,d),u=ye(y.bottom,u),c=ie(y.left,c)}return{width:d-c,height:u-s,x:c,y:s}}function Zo(e){const{width:t,height:n}=kn(e);return{width:t,height:n}}function Yo(e,t,n){const o=ve(t),a=de(t),l=n==="fixed",i=Ce(e,!0,l,t);let r={scrollLeft:0,scrollTop:0};const s=se(0);if((o||!l)&&((Ae(t)!=="body"||Ye(a))&&(r=Je(t)),o)){const h=Ce(t,!0,l,t);s.x=h.x+t.clientLeft,s.y=h.y+t.clientTop}!o&&a&&(s.x=et(a));const d=a&&!o&&!l?xn(a,r):se(0),u=i.left+r.scrollLeft-s.x-d.x,c=i.top+r.scrollTop-s.y-d.y;return{x:u,y:c,width:i.width,height:i.height}}function lt(e){return oe(e).position==="static"}function Xt(e,t){if(!ve(e)||oe(e).position==="fixed")return null;if(t)return t(e);let n=e.offsetParent;return de(e)===n&&(n=n.ownerDocument.body),n}function bn(e,t){const n=K(e);if(Qe(e))return n;if(!ve(e)){let a=Me(e);for(;a&&!Le(a);){if(ne(a)&&!lt(a))return a;a=Me(a)}return n}let o=Xt(e,t);for(;o&&To(o)&&lt(o);)o=Xt(o,t);return o&&Le(o)&&lt(o)&&!Ot(o)?n:o||$o(e)||n}const Qo=async function(e){const t=this.getOffsetParent||bn,n=this.getDimensions,o=await n(e.floating);return{reference:Yo(e.reference,await t(e.floating),e.strategy),floating:{x:0,y:0,width:o.width,height:o.height}}};function Jo(e){return oe(e).direction==="rtl"}const ea={convertOffsetParentRelativeRectToViewportRelativeRect:Vo,getDocumentElement:de,getClippingRect:Go,getOffsetParent:bn,getElementRects:Qo,getClientRects:jo,getDimensions:Zo,getScale:Se,isElement:ne,isRTL:Jo};function Mn(e,t){return e.x===t.x&&e.y===t.y&&e.width===t.width&&e.height===t.height}function ta(e,t,n){let o=null,a;const l=de(e);function i(){var u;clearTimeout(a),(u=o)==null||u.disconnect(),o=null}function r(u,c){u===void 0&&(u=!1),c===void 0&&(c=1),i();const h=e.getBoundingClientRect(),{left:y,top:v,width:w,height:m}=h;if(u||t(),!w||!m)return;const k=$e(v),x=$e(l.clientWidth-(y+w)),b=$e(l.clientHeight-(v+m)),P=$e(y),_={rootMargin:-k+"px "+-x+"px "+-b+"px "+-P+"px",threshold:ie(0,ye(1,c))||1};let B=!0;function z(V){const g=V[0].intersectionRatio;if(!Mn(h,e.getBoundingClientRect()))return r();if(g!==c){if(!B)return r();g?r(!1,g):a=setTimeout(()=>{r(!1,1e-7)},1e3)}B=!1}try{o=new IntersectionObserver(z,{..._,root:l.ownerDocument})}catch{o=new IntersectionObserver(z,_)}o.observe(e)}const s=K(e),d=()=>r(n);return s.addEventListener("resize",d),r(!0),()=>{s.removeEventListener("resize",d),i()}}function na(e,t,n,o){o===void 0&&(o={});const{ancestorScroll:a=!0,ancestorResize:l=!0,elementResize:i=typeof ResizeObserver=="function",layoutShift:r=typeof IntersectionObserver=="function",animationFrame:s=!1}=o,d=At(e),u=a||l?[...d?Te(d):[],...t?Te(t):[]]:[];u.forEach(k=>{a&&k.addEventListener("scroll",n),l&&k.addEventListener("resize",n)});const c=d&&r?ta(d,n,l):null;let h=-1,y=null;i&&(y=new ResizeObserver(k=>{let[x]=k;x&&x.target===d&&y&&t&&(y.unobserve(t),cancelAnimationFrame(h),h=requestAnimationFrame(()=>{var b;(b=y)==null||b.observe(t)})),n()}),d&&!s&&y.observe(d),t&&y.observe(t));let v,w=s?Ce(e):null;s&&m();function m(){const k=Ce(e);w&&!Mn(w,k)&&n(),w=k,v=requestAnimationFrame(m)}return n(),()=>{var k;u.forEach(x=>{a&&x.removeEventListener("scroll",n),l&&x.removeEventListener("resize",n)}),c==null||c(),(k=y)==null||k.disconnect(),y=null,s&&cancelAnimationFrame(v)}}const oa=Do,aa=_o,Gt=Eo,la=Lo,ra=Bo,ia=Po,sa=Ro,ca=(e,t,n)=>{const o=new Map,a=n??{},l={...ea,...a.platform,_c:o};return Ao(e,t,{...a,platform:l})};function da(e){return e!=null&&typeof e=="object"&&"$el"in e}function ft(e){if(da(e)){const t=e.$el;return Ct(t)&&Ae(t)==="#comment"?null:t}return e}function Be(e){return typeof e=="function"?e():p(e)}function ua(e){return{name:"arrow",options:e,fn(t){const n=ft(Be(e.element));return n==null?{}:ia({element:n,padding:e.padding}).fn(t)}}}function Cn(e){return typeof window>"u"?1:(e.ownerDocument.defaultView||window).devicePixelRatio||1}function Zt(e,t){const n=Cn(e);return Math.round(t*n)/n}function pa(e,t,n){n===void 0&&(n={});const o=n.whileElementsMounted,a=R(()=>{var B;return(B=Be(n.open))!=null?B:!0}),l=R(()=>Be(n.middleware)),i=R(()=>{var B;return(B=Be(n.placement))!=null?B:"bottom"}),r=R(()=>{var B;return(B=Be(n.strategy))!=null?B:"absolute"}),s=R(()=>{var B;return(B=Be(n.transform))!=null?B:!0}),d=R(()=>ft(e.value)),u=R(()=>ft(t.value)),c=C(0),h=C(0),y=C(r.value),v=C(i.value),w=ln({}),m=C(!1),k=R(()=>{const B={position:y.value,left:"0",top:"0"};if(!u.value)return B;const z=Zt(u.value,c.value),V=Zt(u.value,h.value);return s.value?{...B,transform:"translate("+z+"px, "+V+"px)",...Cn(u.value)>=1.5&&{willChange:"transform"}}:{position:y.value,left:z+"px",top:V+"px"}});let x;function b(){if(d.value==null||u.value==null)return;const B=a.value;ca(d.value,u.value,{middleware:l.value,placement:i.value,strategy:r.value}).then(z=>{c.value=z.x,h.value=z.y,y.value=z.strategy,v.value=z.placement,w.value=z.middlewareData,m.value=B!==!1})}function P(){typeof x=="function"&&(x(),x=void 0)}function D(){if(P(),o===void 0){b();return}if(d.value!=null&&u.value!=null){x=o(d.value,u.value,b);return}}function _(){a.value||(m.value=!1)}return j([l,i,r,a],b,{flush:"sync"}),j([d,u],D,{flush:"sync"}),j(a,_,{flush:"sync"}),on()&&an(P),{x:Pe(c),y:Pe(h),strategy:Pe(y),placement:Pe(v),middlewareData:Pe(w),isPositioned:Pe(m),floatingStyles:k,update:b}}function Z(e,t){const n=typeof e=="string"&&!t?`${e}Context`:t,o=Symbol(n);return[a=>{const l=cn(o,a);if(l||l===null)return l;throw new Error(`Injection \`${o.toString()}\` not found. Component must be used within ${Array.isArray(e)?`one of the following components: ${e.join(", ")}`:`\`${e}\``}`)},a=>(yn(o,a),a)]}function On(e,t,n){const o=n.originalEvent.target,a=new CustomEvent(e,{bubbles:!1,cancelable:!0,detail:n});t&&o.addEventListener(e,t,{once:!0}),o.dispatchEvent(a)}function fa(e,t){var n;const o=ln();return ee(()=>{o.value=e()},{...t,flush:(n=void 0)!=null?n:"sync"}),po(o)}function Pt(e){return on()?(an(e),!0):!1}function ya(e){let t=!1,n;const o=dn(!0);return(...a)=>(t||(n=o.run(()=>e(...a)),t=!0),n)}function In(e){let t=0,n,o;const a=()=>{t-=1,o&&t<=0&&(o.stop(),n=void 0,o=void 0)};return(...l)=>(t+=1,n||(o=dn(!0),n=o.run(()=>e(...l))),Pt(a),n)}function be(e){return typeof e=="function"?e():p(e)}const me=typeof window<"u"&&typeof document<"u";typeof WorkerGlobalScope<"u"&&globalThis instanceof WorkerGlobalScope;const ha=e=>typeof e<"u",va=Object.prototype.toString,ma=e=>va.call(e)==="[object Object]",ga=()=>{},Yt=ka();function ka(){var e,t;return me&&((e=window==null?void 0:window.navigator)==null?void 0:e.userAgent)&&(/iP(?:ad|hone|od)/.test(window.navigator.userAgent)||((t=window==null?void 0:window.navigator)==null?void 0:t.maxTouchPoints)>2&&/iPad|Macintosh/.test(window==null?void 0:window.navigator.userAgent))}function wa(e){return Ie()}function xa(e,t=1e4){return fo((n,o)=>{let a=be(e),l;const i=()=>setTimeout(()=>{a=be(e),o()},be(t));return Pt(()=>{clearTimeout(l)}),{get(){return n(),a},set(r){a=r,o(),clearTimeout(l),l=i()}}})}function ba(e,t){wa()&&io(e,t)}function ge(e){var t;const n=be(e);return(t=n==null?void 0:n.$el)!=null?t:n}const Et=me?window:void 0;function Ge(...e){let t,n,o,a;if(typeof e[0]=="string"||Array.isArray(e[0])?([n,o,a]=e,t=Et):[t,n,o,a]=e,!t)return ga;Array.isArray(n)||(n=[n]),Array.isArray(o)||(o=[o]);const l=[],i=()=>{l.forEach(u=>u()),l.length=0},r=(u,c,h,y)=>(u.addEventListener(c,h,y),()=>u.removeEventListener(c,h,y)),s=j(()=>[ge(t),be(a)],([u,c])=>{if(i(),!u)return;const h=ma(c)?{...c}:c;l.push(...n.flatMap(y=>o.map(v=>r(u,y,v,h))))},{immediate:!0,flush:"post"}),d=()=>{s(),i()};return Pt(d),d}function Ma(e){return typeof e=="function"?e:typeof e=="string"?t=>t.key===e:Array.isArray(e)?t=>e.includes(t.key):()=>!0}function Ca(...e){let t,n,o={};e.length===3?(t=e[0],n=e[1],o=e[2]):e.length===2?typeof e[1]=="object"?(t=!0,n=e[0],o=e[1]):(t=e[0],n=e[1]):(t=!0,n=e[0]);const{target:a=Et,eventName:l="keydown",passive:i=!1,dedupe:r=!1}=o,s=Ma(t);return Ge(a,l,d=>{d.repeat&&be(r)||s(d)&&n(d)},i)}function Oa(){const e=C(!1),t=Ie();return t&&Oe(()=>{e.value=!0},t),e}function Ia(e){return JSON.parse(JSON.stringify(e))}function _e(e,t,n,o={}){var a,l,i;const{clone:r=!1,passive:s=!1,eventName:d,deep:u=!1,defaultValue:c,shouldEmit:h}=o,y=Ie(),v=n||(y==null?void 0:y.emit)||((a=y==null?void 0:y.$emit)==null?void 0:a.bind(y))||((i=(l=y==null?void 0:y.proxy)==null?void 0:l.$emit)==null?void 0:i.bind(y==null?void 0:y.proxy));let w=d;t||(t="modelValue"),w=w||`update:${t.toString()}`;const m=b=>r?typeof r=="function"?r(b):Ia(b):b,k=()=>ha(e[t])?m(e[t]):c,x=b=>{h?h(b)&&v(w,b):v(w,b)};if(s){const b=k(),P=C(b);let D=!1;return j(()=>e[t],_=>{D||(D=!0,P.value=m(_),W(()=>D=!1))}),j(P,_=>{!D&&(_!==e[t]||u)&&x(_)},{deep:u}),P}else return R({get(){return k()},set(b){x(b)}})}function Bt(e){return e?e.flatMap(t=>t.type===kt?Bt(t.children):[t]):[]}function X(){let e=document.activeElement;if(e==null)return null;for(;e!=null&&e.shadowRoot!=null&&e.shadowRoot.activeElement!=null;)e=e.shadowRoot.activeElement;return e}const Aa=["INPUT","TEXTAREA"];function Pa(e,t,n,o={}){if(!t||o.enableIgnoredElement&&Aa.includes(t.nodeName))return null;const{arrowKeyOptions:a="both",attributeName:l="[data-radix-vue-collection-item]",itemsArray:i=[],loop:r=!0,dir:s="ltr",preventScroll:d=!0,focus:u=!1}=o,[c,h,y,v,w,m]=[e.key==="ArrowRight",e.key==="ArrowLeft",e.key==="ArrowUp",e.key==="ArrowDown",e.key==="Home",e.key==="End"],k=y||v,x=c||h;if(!w&&!m&&(!k&&!x||a==="vertical"&&x||a==="horizontal"&&k))return null;const b=n?Array.from(n.querySelectorAll(l)):i;if(!b.length)return null;d&&e.preventDefault();let P=null;return x||k?P=An(b,t,{goForward:k?v:s==="ltr"?c:h,loop:r}):w?P=b.at(0)||null:m&&(P=b.at(-1)||null),u&&(P==null||P.focus()),P}function An(e,t,n,o=e.length){if(--o===0)return null;const a=e.indexOf(t),l=n.goForward?a+1:a-1;if(!n.loop&&(l<0||l>=e.length))return null;const i=(l+e.length)%e.length,r=e[i];return r?r.hasAttribute("disabled")&&r.getAttribute("disabled")!=="false"?An(e,r,n,o):r:null}function rt(e){if(e===null||typeof e!="object")return!1;const t=Object.getPrototypeOf(e);return t!==null&&t!==Object.prototype&&Object.getPrototypeOf(t)!==null||Symbol.iterator in e?!1:Symbol.toStringTag in e?Object.prototype.toString.call(e)==="[object Module]":!0}function yt(e,t,n=".",o){if(!rt(t))return yt(e,{},n);const a=Object.assign({},t);for(const l in e){if(l==="__proto__"||l==="constructor")continue;const i=e[l];i!=null&&(Array.isArray(i)&&Array.isArray(a[l])?a[l]=[...i,...a[l]]:rt(i)&&rt(a[l])?a[l]=yt(i,a[l],(n?`${n}.`:"")+l.toString()):a[l]=i)}return a}function Ea(e){return(...t)=>t.reduce((n,o)=>yt(n,o,""),{})}const Ba=Ea(),[St]=Z("ConfigProvider");let Sa="useandom-26T198340PX75pxJACKVERYMINDBUSHWOLF_GQZbfghjklqvwyzrict",Da=(e=21)=>{let t="",n=e;for(;n--;)t+=Sa[Math.random()*64|0];return t};const _a=In(()=>{const e=C(new Map),t=C(),n=R(()=>{for(const i of e.value.values())if(i)return!0;return!1}),o=St({scrollBody:C(!0)});let a=null;const l=()=>{document.body.style.paddingRight="",document.body.style.marginRight="",document.body.style.pointerEvents="",document.body.style.removeProperty("--scrollbar-width"),document.body.style.overflow=t.value??"",Yt&&(a==null||a()),t.value=void 0};return j(n,(i,r)=>{var s;if(!me)return;if(!i){r&&l();return}t.value===void 0&&(t.value=document.body.style.overflow);const d=window.innerWidth-document.documentElement.clientWidth,u={padding:d,margin:0},c=(s=o.scrollBody)!=null&&s.value?typeof o.scrollBody.value=="object"?Ba({padding:o.scrollBody.value.padding===!0?d:o.scrollBody.value.padding,margin:o.scrollBody.value.margin===!0?d:o.scrollBody.value.margin},u):u:{padding:0,margin:0};d>0&&(document.body.style.paddingRight=typeof c.padding=="number"?`${c.padding}px`:String(c.padding),document.body.style.marginRight=typeof c.margin=="number"?`${c.margin}px`:String(c.margin),document.body.style.setProperty("--scrollbar-width",`${d}px`),document.body.style.overflow="hidden"),Yt&&(a=Ge(document,"touchmove",h=>Ra(h),{passive:!1})),W(()=>{document.body.style.pointerEvents="none",document.body.style.overflow="hidden"})},{immediate:!0,flush:"sync"}),e});function Dt(e){const t=Da(6),n=_a();n.value.set(t,e??!1);const o=R({get:()=>n.value.get(t)??!1,set:a=>n.value.set(t,a)});return ba(()=>{n.value.delete(t)}),o}function Pn(e){const t=window.getComputedStyle(e);if(t.overflowX==="scroll"||t.overflowY==="scroll"||t.overflowX==="auto"&&e.clientWidth<e.scrollWidth||t.overflowY==="auto"&&e.clientHeight<e.scrollHeight)return!0;{const n=e.parentNode;return!(n instanceof Element)||n.tagName==="BODY"?!1:Pn(n)}}function Ra(e){const t=e||window.event,n=t.target;return n instanceof Element&&Pn(n)?!1:t.touches.length>1?!0:(t.preventDefault&&t.cancelable&&t.preventDefault(),!1)}const La="data-radix-vue-collection-item";function Ta(e,t=La){const n=Symbol();return{createCollection:o=>{const a=C([]);function l(){const i=ge(o);return i?a.value=Array.from(i.querySelectorAll(`[${t}]:not([data-disabled])`)):a.value=[]}return co(()=>{a.value=[]}),Oe(l),uo(l),j(()=>o==null?void 0:o.value,l,{immediate:!0}),yn(n,a),a},injectCollection:()=>cn(n,C([]))}}function tt(e){const t=St({dir:C("ltr")});return R(()=>{var n;return(e==null?void 0:e.value)||((n=t.dir)==null?void 0:n.value)||"ltr"})}function Re(e){const t=Ie(),n=t==null?void 0:t.type.emits,o={};return n!=null&&n.length||console.warn(`No emitted event found. Please check component: ${t==null?void 0:t.type.__name}`),n==null||n.forEach(a=>{o[no(sn(a))]=(...l)=>e(a,...l)}),o}let it=0;function En(){ee(e=>{if(!me)return;const t=document.querySelectorAll("[data-radix-focus-guard]");document.body.insertAdjacentElement("afterbegin",t[0]??Qt()),document.body.insertAdjacentElement("beforeend",t[1]??Qt()),it++,e(()=>{it===1&&document.querySelectorAll("[data-radix-focus-guard]").forEach(n=>n.remove()),it--})})}function Qt(){const e=document.createElement("span");return e.setAttribute("data-radix-focus-guard",""),e.tabIndex=0,e.style.outline="none",e.style.opacity="0",e.style.position="fixed",e.style.pointerEvents="none",e}function za(e){return R(()=>{var t;return be(e)?!!((t=ge(e))!=null&&t.closest("form")):!0})}function Bn(e){const t=Ie(),n=Object.keys((t==null?void 0:t.type.props)??{}).reduce((a,l)=>{const i=(t==null?void 0:t.type.props[l]).default;return i!==void 0&&(a[l]=i),a},{}),o=ho(e);return R(()=>{const a={},l=(t==null?void 0:t.vnode.props)??{};return Object.keys(l).forEach(i=>{a[sn(i)]=l[i]}),Object.keys({...n,...a}).reduce((i,r)=>(o.value[r]!==void 0&&(i[r]=o.value[r]),i),{})})}function ke(e,t){const n=Bn(e),o=t?Re(t):{};return R(()=>({...n.value,...o}))}function T(){const e=Ie(),t=C(),n=R(()=>{var i,r;return["#text","#comment"].includes((i=t.value)==null?void 0:i.$el.nodeName)?(r=t.value)==null?void 0:r.$el.nextElementSibling:ge(t)}),o=Object.assign({},e.exposed),a={};for(const i in e.props)Object.defineProperty(a,i,{enumerable:!0,configurable:!0,get:()=>e.props[i]});if(Object.keys(o).length>0)for(const i in o)Object.defineProperty(a,i,{enumerable:!0,configurable:!0,get:()=>o[i]});Object.defineProperty(a,"$el",{enumerable:!0,configurable:!0,get:()=>e.vnode.el}),e.exposed=a;function l(i){t.value=i,i&&(Object.defineProperty(a,"$el",{enumerable:!0,configurable:!0,get:()=>i instanceof Element?i:i.$el}),e.exposed=a)}return{forwardRef:l,currentRef:t,currentElement:n}}var qa=function(e){if(typeof document>"u")return null;var t=Array.isArray(e)?e[0]:e;return t.ownerDocument.body},Ee=new WeakMap,Fe=new WeakMap,He={},st=0,Sn=function(e){return e&&(e.host||Sn(e.parentNode))},$a=function(e,t){return t.map(function(n){if(e.contains(n))return n;var o=Sn(n);return o&&e.contains(o)?o:(console.error("aria-hidden",n,"in not contained inside",e,". Doing nothing"),null)}).filter(function(n){return!!n})},Fa=function(e,t,n,o){var a=$a(t,Array.isArray(e)?e:[e]);He[n]||(He[n]=new WeakMap);var l=He[n],i=[],r=new Set,s=new Set(a),d=function(c){!c||r.has(c)||(r.add(c),d(c.parentNode))};a.forEach(d);var u=function(c){!c||s.has(c)||Array.prototype.forEach.call(c.children,function(h){if(r.has(h))u(h);else try{var y=h.getAttribute(o),v=y!==null&&y!=="false",w=(Ee.get(h)||0)+1,m=(l.get(h)||0)+1;Ee.set(h,w),l.set(h,m),i.push(h),w===1&&v&&Fe.set(h,!0),m===1&&h.setAttribute(n,"true"),v||h.setAttribute(o,"true")}catch(k){console.error("aria-hidden: cannot operate on ",h,k)}})};return u(t),r.clear(),st++,function(){i.forEach(function(c){var h=Ee.get(c)-1,y=l.get(c)-1;Ee.set(c,h),l.set(c,y),h||(Fe.has(c)||c.removeAttribute(o),Fe.delete(c)),y||c.removeAttribute(n)}),st--,st||(Ee=new WeakMap,Ee=new WeakMap,Fe=new WeakMap,He={})}},Ha=function(e,t,n){n===void 0&&(n="data-aria-hidden");var o=Array.from(Array.isArray(e)?e:[e]),a=qa(e);return a?(o.push.apply(o,Array.from(a.querySelectorAll("[aria-live]"))),Fa(o,a,n,"aria-hidden")):function(){return null}};function _t(e){let t;j(()=>ge(e),n=>{n?t=Ha(n):t&&t()}),wt(()=>{t&&t()})}let Va=0;function ze(e,t="radix"){const n=St({useId:void 0});return Ft?`${t}-${Ft()}`:n.useId?`${t}-${n.useId()}`:`${t}-${++Va}`}function ja(e){const t=C(),n=R(()=>{var a;return((a=t.value)==null?void 0:a.width)??0}),o=R(()=>{var a;return((a=t.value)==null?void 0:a.height)??0});return Oe(()=>{const a=ge(e);if(a){t.value={width:a.offsetWidth,height:a.offsetHeight};const l=new ResizeObserver(i=>{if(!Array.isArray(i)||!i.length)return;const r=i[0];let s,d;if("borderBoxSize"in r){const u=r.borderBoxSize,c=Array.isArray(u)?u[0]:u;s=c.inlineSize,d=c.blockSize}else s=a.offsetWidth,d=a.offsetHeight;t.value={width:s,height:d}});return l.observe(a,{box:"border-box"}),()=>l.unobserve(a)}else t.value=void 0}),{width:n,height:o}}function Na(e,t){const n=C(e);function o(a){return t[n.value][a]??n.value}return{state:n,dispatch:a=>{n.value=o(a)}}}const Wa="data-item-text";function Ua(e){const t=xa("",1e3);return{search:t,handleTypeaheadSearch:(n,o)=>{if(!(e!=null&&e.value)&&!o)return;t.value=t.value+n;const a=(e==null?void 0:e.value)??o,l=X(),i=a.map(c=>{var h;return{ref:c,textValue:((h=(c.querySelector(`[${Wa}]`)??c).textContent)==null?void 0:h.trim())??""}}),r=i.find(c=>c.ref===l),s=i.map(c=>c.textValue),d=Xa(s,t.value,r==null?void 0:r.textValue),u=i.find(c=>c.textValue===d);return u&&u.ref.focus(),u==null?void 0:u.ref},resetTypeahead:()=>{t.value=""}}}function Ka(e,t){return e.map((n,o)=>e[(t+o)%e.length])}function Xa(e,t,n){const o=t.length>1&&Array.from(t).every(r=>r===t[0])?t[0]:t,a=n?e.indexOf(n):-1;let l=Ka(e,Math.max(a,0));o.length===1&&(l=l.filter(r=>r!==n));const i=l.find(r=>r.toLowerCase().startsWith(o.toLowerCase()));return i!==n?i:void 0}const Rt=I({name:"PrimitiveSlot",inheritAttrs:!1,setup(e,{attrs:t,slots:n}){return()=>{var o,a;if(!n.default)return null;const l=Bt(n.default()),i=l.findIndex(u=>u.type!==oo);if(i===-1)return l;const r=l[i];(o=r.props)==null||delete o.ref;const s=r.props?q(t,r.props):t;t.class&&(a=r.props)!=null&&a.class&&delete r.props.class;const d=ao(r,s);for(const u in s)u.startsWith("on")&&(d.props||(d.props={}),d.props[u]=s[u]);return l.length===1?d:(l[i]=d,l)}}}),H=I({name:"Primitive",inheritAttrs:!1,props:{asChild:{type:Boolean,default:!1},as:{type:[String,Object],default:"div"}},setup(e,{attrs:t,slots:n}){const o=e.asChild?"template":e.as;return typeof o=="string"&&["area","img","input"].includes(o)?()=>re(o,t):o!=="template"?()=>re(e.as,t,{default:n.default}):()=>re(Rt,t,{default:n.default})}});function Dn(){const e=C(),t=R(()=>{var n,o;return["#text","#comment"].includes((n=e.value)==null?void 0:n.$el.nodeName)?(o=e.value)==null?void 0:o.$el.nextElementSibling:ge(e)});return{primitiveElement:e,currentElement:t}}function Ga(e,t){var n;const o=C({}),a=C("none"),l=C(e),i=e.value?"mounted":"unmounted";let r;const s=((n=t.value)==null?void 0:n.ownerDocument.defaultView)??Et,{state:d,dispatch:u}=Na(i,{mounted:{UNMOUNT:"unmounted",ANIMATION_OUT:"unmountSuspended"},unmountSuspended:{MOUNT:"mounted",ANIMATION_END:"unmounted"},unmounted:{MOUNT:"mounted"}}),c=m=>{var k;if(me){const x=new CustomEvent(m,{bubbles:!1,cancelable:!1});(k=t.value)==null||k.dispatchEvent(x)}};j(e,async(m,k)=>{var x;const b=k!==m;if(await W(),b){const P=a.value,D=Ve(t.value);m?(u("MOUNT"),c("enter"),D==="none"&&c("after-enter")):D==="none"||((x=o.value)==null?void 0:x.display)==="none"?(u("UNMOUNT"),c("leave"),c("after-leave")):k&&P!==D?(u("ANIMATION_OUT"),c("leave")):(u("UNMOUNT"),c("after-leave"))}},{immediate:!0});const h=m=>{const k=Ve(t.value),x=k.includes(m.animationName),b=d.value==="mounted"?"enter":"leave";if(m.target===t.value&&x&&(c(`after-${b}`),u("ANIMATION_END"),!l.value)){const P=t.value.style.animationFillMode;t.value.style.animationFillMode="forwards",r=s==null?void 0:s.setTimeout(()=>{var D;((D=t.value)==null?void 0:D.style.animationFillMode)==="forwards"&&(t.value.style.animationFillMode=P)})}m.target===t.value&&k==="none"&&u("ANIMATION_END")},y=m=>{m.target===t.value&&(a.value=Ve(t.value))},v=j(t,(m,k)=>{m?(o.value=getComputedStyle(m),m.addEventListener("animationstart",y),m.addEventListener("animationcancel",h),m.addEventListener("animationend",h)):(u("ANIMATION_END"),r!==void 0&&(s==null||s.clearTimeout(r)),k==null||k.removeEventListener("animationstart",y),k==null||k.removeEventListener("animationcancel",h),k==null||k.removeEventListener("animationend",h))},{immediate:!0}),w=j(d,()=>{const m=Ve(t.value);a.value=d.value==="mounted"?m:"none"});return wt(()=>{v(),w()}),{isPresent:R(()=>["mounted","unmountSuspended"].includes(d.value))}}function Ve(e){return e&&getComputedStyle(e).animationName||"none"}const nt=I({name:"Presence",props:{present:{type:Boolean,required:!0},forceMount:{type:Boolean}},slots:{},setup(e,{slots:t,expose:n}){var o;const{present:a,forceMount:l}=ae(e),i=C(),{isPresent:r}=Ga(a,i);n({present:r});let s=t.default({present:r});s=Bt(s||[]);const d=Ie();if(s&&(s==null?void 0:s.length)>1){const u=(o=d==null?void 0:d.parent)!=null&&o.type.name?`<${d.parent.type.name} />`:"component";throw new Error([`Detected an invalid children for \`${u}\` for  \`Presence\` component.`,"","Note: Presence works similarly to `v-if` directly, but it waits for animation/transition to finished before unmounting. So it expect only one direct child of valid VNode type.","You can apply a few solutions:",["Provide a single child element so that `presence` directive attach correctly.","Ensure the first child is an actual element instead of a raw text node or comment node."].map(c=>`  - ${c}`).join(`
`)].join(`
`))}return()=>l.value||a.value||r.value?re(t.default({present:r})[0],{ref:u=>{const c=ge(u);return typeof(c==null?void 0:c.hasAttribute)>"u"||(c!=null&&c.hasAttribute("data-radix-popper-content-wrapper")?i.value=c.firstElementChild:i.value=c),c}}):null}}),[ue,Za]=Z("DialogRoot"),Jl=I({inheritAttrs:!1,__name:"DialogRoot",props:{open:{type:Boolean,default:void 0},defaultOpen:{type:Boolean,default:!1},modal:{type:Boolean,default:!0}},emits:["update:open"],setup(e,{emit:t}){const n=e,o=_e(n,"open",t,{defaultValue:n.defaultOpen,passive:n.open===void 0}),a=C(),l=C(),{modal:i}=ae(n);return Za({open:o,modal:i,openModal:()=>{o.value=!0},onOpenChange:r=>{o.value=r},onOpenToggle:()=>{o.value=!o.value},contentId:"",titleId:"",descriptionId:"",triggerElement:a,contentElement:l}),(r,s)=>A(r.$slots,"default",{open:p(o)})}}),Lt=I({__name:"Teleport",props:{to:{default:"body"},disabled:{type:Boolean},forceMount:{type:Boolean}},setup(e){const t=Oa();return(n,o)=>p(t)||n.forceMount?(O(),E(ro,{key:0,to:n.to,disabled:n.disabled},[A(n.$slots,"default")],8,["to","disabled"])):gt("",!0)}}),er=I({__name:"DialogPortal",props:{to:{},disabled:{type:Boolean},forceMount:{type:Boolean}},setup(e){const t=e;return(n,o)=>(O(),E(p(Lt),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),Ya="dismissableLayer.pointerDownOutside",Qa="dismissableLayer.focusOutside";function _n(e,t){const n=t.closest("[data-dismissable-layer]"),o=e.dataset.dismissableLayer===""?e:e.querySelector("[data-dismissable-layer]"),a=Array.from(e.ownerDocument.querySelectorAll("[data-dismissable-layer]"));return!!(n&&o===n||a.indexOf(o)<a.indexOf(n))}function Ja(e,t){var n;const o=((n=t==null?void 0:t.value)==null?void 0:n.ownerDocument)??(globalThis==null?void 0:globalThis.document),a=C(!1),l=C(()=>{});return ee(i=>{if(!me)return;const r=async d=>{const u=d.target;if(t!=null&&t.value){if(_n(t.value,u)){a.value=!1;return}if(d.target&&!a.value){let c=function(){On(Ya,e,h)};const h={originalEvent:d};d.pointerType==="touch"?(o.removeEventListener("click",l.value),l.value=c,o.addEventListener("click",l.value,{once:!0})):c()}else o.removeEventListener("click",l.value);a.value=!1}},s=window.setTimeout(()=>{o.addEventListener("pointerdown",r)},0);i(()=>{window.clearTimeout(s),o.removeEventListener("pointerdown",r),o.removeEventListener("click",l.value)})}),{onPointerDownCapture:()=>a.value=!0}}function el(e,t){var n;const o=((n=t==null?void 0:t.value)==null?void 0:n.ownerDocument)??(globalThis==null?void 0:globalThis.document),a=C(!1);return ee(l=>{if(!me)return;const i=async r=>{t!=null&&t.value&&(await W(),!(!t.value||_n(t.value,r.target))&&r.target&&!a.value&&On(Qa,e,{originalEvent:r}))};o.addEventListener("focusin",i),l(()=>o.removeEventListener("focusin",i))}),{onFocusCapture:()=>a.value=!0,onBlurCapture:()=>a.value=!1}}const le=fn({layersRoot:new Set,layersWithOutsidePointerEventsDisabled:new Set,branches:new Set}),Tt=I({__name:"DismissableLayer",props:{disableOutsidePointerEvents:{type:Boolean,default:!1},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","dismiss"],setup(e,{emit:t}){const n=e,o=t,{forwardRef:a,currentElement:l}=T(),i=R(()=>{var v;return((v=l.value)==null?void 0:v.ownerDocument)??globalThis.document}),r=R(()=>le.layersRoot),s=R(()=>l.value?Array.from(r.value).indexOf(l.value):-1),d=R(()=>le.layersWithOutsidePointerEventsDisabled.size>0),u=R(()=>{const v=Array.from(r.value),[w]=[...le.layersWithOutsidePointerEventsDisabled].slice(-1),m=v.indexOf(w);return s.value>=m}),c=Ja(async v=>{const w=[...le.branches].some(m=>m==null?void 0:m.contains(v.target));!u.value||w||(o("pointerDownOutside",v),o("interactOutside",v),await W(),v.defaultPrevented||o("dismiss"))},l),h=el(v=>{[...le.branches].some(w=>w==null?void 0:w.contains(v.target))||(o("focusOutside",v),o("interactOutside",v),v.defaultPrevented||o("dismiss"))},l);Ca("Escape",v=>{s.value===r.value.size-1&&(o("escapeKeyDown",v),v.defaultPrevented||o("dismiss"))});let y;return ee(v=>{l.value&&(n.disableOutsidePointerEvents&&(le.layersWithOutsidePointerEventsDisabled.size===0&&(y=i.value.body.style.pointerEvents,i.value.body.style.pointerEvents="none"),le.layersWithOutsidePointerEventsDisabled.add(l.value)),r.value.add(l.value),v(()=>{n.disableOutsidePointerEvents&&le.layersWithOutsidePointerEventsDisabled.size===1&&(i.value.body.style.pointerEvents=y)}))}),ee(v=>{v(()=>{l.value&&(r.value.delete(l.value),le.layersWithOutsidePointerEventsDisabled.delete(l.value))})}),(v,w)=>(O(),E(p(H),{ref:p(a),"as-child":v.asChild,as:v.as,"data-dismissable-layer":"",style:pn({pointerEvents:d.value?u.value?"auto":"none":void 0}),onFocusCapture:p(h).onFocusCapture,onBlurCapture:p(h).onBlurCapture,onPointerdownCapture:p(c).onPointerDownCapture},{default:M(()=>[A(v.$slots,"default")]),_:3},8,["as-child","as","style","onFocusCapture","onBlurCapture","onPointerdownCapture"]))}}),ct="focusScope.autoFocusOnMount",dt="focusScope.autoFocusOnUnmount",Jt={bubbles:!1,cancelable:!0};function tl(e,{select:t=!1}={}){const n=X();for(const o of e)if(fe(o,{select:t}),X()!==n)return!0}function nl(e){const t=Rn(e),n=en(t,e),o=en(t.reverse(),e);return[n,o]}function Rn(e){const t=[],n=document.createTreeWalker(e,NodeFilter.SHOW_ELEMENT,{acceptNode:o=>{const a=o.tagName==="INPUT"&&o.type==="hidden";return o.disabled||o.hidden||a?NodeFilter.FILTER_SKIP:o.tabIndex>=0?NodeFilter.FILTER_ACCEPT:NodeFilter.FILTER_SKIP}});for(;n.nextNode();)t.push(n.currentNode);return t}function en(e,t){for(const n of e)if(!ol(n,{upTo:t}))return n}function ol(e,{upTo:t}){if(getComputedStyle(e).visibility==="hidden")return!0;for(;e;){if(t!==void 0&&e===t)return!1;if(getComputedStyle(e).display==="none")return!0;e=e.parentElement}return!1}function al(e){return e instanceof HTMLInputElement&&"select"in e}function fe(e,{select:t=!1}={}){if(e&&e.focus){const n=X();e.focus({preventScroll:!0}),e!==n&&al(e)&&t&&e.select()}}const ll=ya(()=>C([]));function rl(){const e=ll();return{add(t){const n=e.value[0];t!==n&&(n==null||n.pause()),e.value=tn(e.value,t),e.value.unshift(t)},remove(t){var n;e.value=tn(e.value,t),(n=e.value[0])==null||n.resume()}}}function tn(e,t){const n=[...e],o=n.indexOf(t);return o!==-1&&n.splice(o,1),n}function il(e){return e.filter(t=>t.tagName!=="A")}const zt=I({__name:"FocusScope",props:{loop:{type:Boolean,default:!1},trapped:{type:Boolean,default:!1},asChild:{type:Boolean},as:{}},emits:["mountAutoFocus","unmountAutoFocus"],setup(e,{emit:t}){const n=e,o=t,{currentRef:a,currentElement:l}=T(),i=C(null),r=rl(),s=fn({paused:!1,pause(){this.paused=!0},resume(){this.paused=!1}});ee(u=>{if(!me)return;const c=l.value;if(!n.trapped)return;function h(m){if(s.paused||!c)return;const k=m.target;c.contains(k)?i.value=k:fe(i.value,{select:!0})}function y(m){if(s.paused||!c)return;const k=m.relatedTarget;k!==null&&(c.contains(k)||fe(i.value,{select:!0}))}function v(m){c.contains(i.value)||fe(c)}document.addEventListener("focusin",h),document.addEventListener("focusout",y);const w=new MutationObserver(v);c&&w.observe(c,{childList:!0,subtree:!0}),u(()=>{document.removeEventListener("focusin",h),document.removeEventListener("focusout",y),w.disconnect()})}),ee(async u=>{const c=l.value;if(await W(),!c)return;r.add(s);const h=X();if(!c.contains(h)){const y=new CustomEvent(ct,Jt);c.addEventListener(ct,v=>o("mountAutoFocus",v)),c.dispatchEvent(y),y.defaultPrevented||(tl(il(Rn(c)),{select:!0}),X()===h&&fe(c))}u(()=>{c.removeEventListener(ct,w=>o("mountAutoFocus",w));const y=new CustomEvent(dt,Jt),v=w=>{o("unmountAutoFocus",w)};c.addEventListener(dt,v),c.dispatchEvent(y),setTimeout(()=>{y.defaultPrevented||fe(h??document.body,{select:!0}),c.removeEventListener(dt,v),r.remove(s)},0)})});function d(u){if(!n.loop&&!n.trapped||s.paused)return;const c=u.key==="Tab"&&!u.altKey&&!u.ctrlKey&&!u.metaKey,h=X();if(c&&h){const y=u.currentTarget,[v,w]=nl(y);v&&w?!u.shiftKey&&h===w?(u.preventDefault(),n.loop&&fe(v,{select:!0})):u.shiftKey&&h===v&&(u.preventDefault(),n.loop&&fe(w,{select:!0})):h===y&&u.preventDefault()}}return(u,c)=>(O(),E(p(H),{ref_key:"currentRef",ref:a,tabindex:"-1","as-child":u.asChild,as:u.as,onKeydown:d},{default:M(()=>[A(u.$slots,"default")]),_:3},8,["as-child","as"]))}}),sl="menu.itemSelect",ht=["Enter"," "],cl=["ArrowDown","PageUp","Home"],Ln=["ArrowUp","PageDown","End"],dl=[...cl,...Ln];[...ht],[...ht];function Tn(e){return e?"open":"closed"}function ul(e){const t=X();for(const n of e)if(n===t||(n.focus(),X()!==t))return}function pl(e,t){const{x:n,y:o}=e;let a=!1;for(let l=0,i=t.length-1;l<t.length;i=l++){const r=t[l].x,s=t[l].y,d=t[i].x,u=t[i].y;s>o!=u>o&&n<(d-r)*(o-s)/(u-s)+r&&(a=!a)}return a}function fl(e,t){if(!t)return!1;const n={x:e.clientX,y:e.clientY};return pl(n,t)}function vt(e){return e.pointerType==="mouse"}const zn=I({__name:"DialogContentImpl",props:{forceMount:{type:Boolean},trapFocus:{type:Boolean},disableOutsidePointerEvents:{type:Boolean},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=e,o=t,a=ue(),{forwardRef:l,currentElement:i}=T();return a.titleId||(a.titleId=ze(void 0,"radix-vue-dialog-title")),a.descriptionId||(a.descriptionId=ze(void 0,"radix-vue-dialog-description")),Oe(()=>{a.contentElement=i,X()!==document.body&&(a.triggerElement.value=X())}),(r,s)=>(O(),E(p(zt),{"as-child":"",loop:"",trapped:n.trapFocus,onMountAutoFocus:s[5]||(s[5]=d=>o("openAutoFocus",d)),onUnmountAutoFocus:s[6]||(s[6]=d=>o("closeAutoFocus",d))},{default:M(()=>[N(p(Tt),q({id:p(a).contentId,ref:p(l),as:r.as,"as-child":r.asChild,"disable-outside-pointer-events":r.disableOutsidePointerEvents,role:"dialog","aria-describedby":p(a).descriptionId,"aria-labelledby":p(a).titleId,"data-state":p(Tn)(p(a).open.value)},r.$attrs,{onDismiss:s[0]||(s[0]=d=>p(a).onOpenChange(!1)),onEscapeKeyDown:s[1]||(s[1]=d=>o("escapeKeyDown",d)),onFocusOutside:s[2]||(s[2]=d=>o("focusOutside",d)),onInteractOutside:s[3]||(s[3]=d=>o("interactOutside",d)),onPointerDownOutside:s[4]||(s[4]=d=>o("pointerDownOutside",d))}),{default:M(()=>[A(r.$slots,"default")]),_:3},16,["id","as","as-child","disable-outside-pointer-events","aria-describedby","aria-labelledby","data-state"])]),_:3},8,["trapped"]))}}),yl=I({__name:"DialogContentModal",props:{forceMount:{type:Boolean},trapFocus:{type:Boolean},disableOutsidePointerEvents:{type:Boolean},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=e,o=t,a=ue(),l=Re(o),{forwardRef:i,currentElement:r}=T();return _t(r),(s,d)=>(O(),E(zn,q({...n,...p(l)},{ref:p(i),"trap-focus":p(a).open.value,"disable-outside-pointer-events":!0,onCloseAutoFocus:d[0]||(d[0]=u=>{var c;u.defaultPrevented||(u.preventDefault(),(c=p(a).triggerElement.value)==null||c.focus())}),onPointerDownOutside:d[1]||(d[1]=u=>{const c=u.detail.originalEvent,h=c.button===0&&c.ctrlKey===!0;(c.button===2||h)&&u.preventDefault()}),onFocusOutside:d[2]||(d[2]=u=>{u.preventDefault()})}),{default:M(()=>[A(s.$slots,"default")]),_:3},16,["trap-focus"]))}}),hl=I({__name:"DialogContentNonModal",props:{forceMount:{type:Boolean},trapFocus:{type:Boolean},disableOutsidePointerEvents:{type:Boolean},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=e,o=Re(t);T();const a=ue(),l=C(!1),i=C(!1);return(r,s)=>(O(),E(zn,q({...n,...p(o)},{"trap-focus":!1,"disable-outside-pointer-events":!1,onCloseAutoFocus:s[0]||(s[0]=d=>{var u;d.defaultPrevented||(l.value||(u=p(a).triggerElement.value)==null||u.focus(),d.preventDefault()),l.value=!1,i.value=!1}),onInteractOutside:s[1]||(s[1]=d=>{var u;d.defaultPrevented||(l.value=!0,d.detail.originalEvent.type==="pointerdown"&&(i.value=!0));const c=d.target;(u=p(a).triggerElement.value)!=null&&u.contains(c)&&d.preventDefault(),d.detail.originalEvent.type==="focusin"&&i.value&&d.preventDefault()})}),{default:M(()=>[A(r.$slots,"default")]),_:3},16))}}),tr=I({__name:"DialogContent",props:{forceMount:{type:Boolean},trapFocus:{type:Boolean},disableOutsidePointerEvents:{type:Boolean},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=e,o=t,a=ue(),l=Re(o),{forwardRef:i}=T();return(r,s)=>(O(),E(p(nt),{present:r.forceMount||p(a).open.value},{default:M(()=>[p(a).modal.value?(O(),E(yl,q({key:0,ref:p(i)},{...n,...p(l),...r.$attrs}),{default:M(()=>[A(r.$slots,"default")]),_:3},16)):(O(),E(hl,q({key:1,ref:p(i)},{...n,...p(l),...r.$attrs}),{default:M(()=>[A(r.$slots,"default")]),_:3},16))]),_:3},8,["present"]))}}),vl=I({__name:"DialogOverlayImpl",props:{asChild:{type:Boolean},as:{}},setup(e){const t=ue();return Dt(!0),T(),(n,o)=>(O(),E(p(H),{as:n.as,"as-child":n.asChild,"data-state":p(t).open.value?"open":"closed",style:{"pointer-events":"auto"}},{default:M(()=>[A(n.$slots,"default")]),_:3},8,["as","as-child","data-state"]))}}),nr=I({__name:"DialogOverlay",props:{forceMount:{type:Boolean},asChild:{type:Boolean},as:{}},setup(e){const t=ue(),{forwardRef:n}=T();return(o,a)=>{var l;return(l=p(t))!=null&&l.modal.value?(O(),E(p(nt),{key:0,present:o.forceMount||p(t).open.value},{default:M(()=>[N(vl,q(o.$attrs,{ref:p(n),as:o.as,"as-child":o.asChild}),{default:M(()=>[A(o.$slots,"default")]),_:3},16,["as","as-child"])]),_:3},8,["present"])):gt("",!0)}}}),or=I({__name:"DialogClose",props:{asChild:{type:Boolean},as:{default:"button"}},setup(e){const t=e;T();const n=ue();return(o,a)=>(O(),E(p(H),q(t,{type:o.as==="button"?"button":void 0,onClick:a[0]||(a[0]=l=>p(n).onOpenChange(!1))}),{default:M(()=>[A(o.$slots,"default")]),_:3},16,["type"]))}}),ar=I({__name:"DialogTitle",props:{asChild:{type:Boolean},as:{default:"h2"}},setup(e){const t=e,n=ue();return T(),(o,a)=>(O(),E(p(H),q(t,{id:p(n).titleId}),{default:M(()=>[A(o.$slots,"default")]),_:3},16,["id"]))}}),lr=I({__name:"DialogDescription",props:{asChild:{type:Boolean},as:{default:"p"}},setup(e){const t=e;T();const n=ue();return(o,a)=>(O(),E(p(H),q(t,{id:p(n).descriptionId}),{default:M(()=>[A(o.$slots,"default")]),_:3},16,["id"]))}}),[qn,ml]=Z("PopperRoot"),$n=I({inheritAttrs:!1,__name:"PopperRoot",setup(e){const t=C();return ml({anchor:t,onAnchorChange:n=>t.value=n}),(n,o)=>A(n.$slots,"default")}}),Fn=I({__name:"PopperAnchor",props:{element:{},asChild:{type:Boolean},as:{}},setup(e){const t=e,{forwardRef:n,currentElement:o}=T(),a=qn();return ee(()=>{a.onAnchorChange(t.element??o.value)}),(l,i)=>(O(),E(p(H),{ref:p(n),as:l.as,"as-child":l.asChild},{default:M(()=>[A(l.$slots,"default")]),_:3},8,["as","as-child"]))}});function gl(e){return e!==null}function kl(e){return{name:"transformOrigin",options:e,fn(t){var n,o,a;const{placement:l,rects:i,middlewareData:r}=t,s=((n=r.arrow)==null?void 0:n.centerOffset)!==0,d=s?0:e.arrowWidth,u=s?0:e.arrowHeight,[c,h]=mt(l),y={start:"0%",center:"50%",end:"100%"}[h],v=(((o=r.arrow)==null?void 0:o.x)??0)+d/2,w=(((a=r.arrow)==null?void 0:a.y)??0)+u/2;let m="",k="";return c==="bottom"?(m=s?y:`${v}px`,k=`${-u}px`):c==="top"?(m=s?y:`${v}px`,k=`${i.floating.height+u}px`):c==="right"?(m=`${-u}px`,k=s?y:`${w}px`):c==="left"&&(m=`${i.floating.width+u}px`,k=s?y:`${w}px`),{data:{x:m,y:k}}}}}function mt(e){const[t,n="center"]=e.split("-");return[t,n]}const Hn={side:"bottom",sideOffset:0,align:"center",alignOffset:0,arrowPadding:0,avoidCollisions:!0,collisionBoundary:()=>[],collisionPadding:0,sticky:"partial",hideWhenDetached:!1,updatePositionStrategy:"optimized",prioritizePosition:!1},[rr,wl]=Z("PopperContent"),Vn=I({inheritAttrs:!1,__name:"PopperContent",props:un({side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{}},{...Hn}),emits:["placed"],setup(e,{emit:t}){const n=e,o=t,a=qn(),{forwardRef:l,currentElement:i}=T(),r=C(),s=C(),{width:d,height:u}=ja(s),c=R(()=>n.side+(n.align!=="center"?`-${n.align}`:"")),h=R(()=>typeof n.collisionPadding=="number"?n.collisionPadding:{top:0,right:0,bottom:0,left:0,...n.collisionPadding}),y=R(()=>Array.isArray(n.collisionBoundary)?n.collisionBoundary:[n.collisionBoundary]),v=R(()=>({padding:h.value,boundary:y.value.filter(gl),altBoundary:y.value.length>0})),w=fa(()=>[oa({mainAxis:n.sideOffset+u.value,alignmentAxis:n.alignOffset}),n.prioritizePosition&&n.avoidCollisions&&Gt({...v.value}),n.avoidCollisions&&aa({mainAxis:!0,crossAxis:!!n.prioritizePosition,limiter:n.sticky==="partial"?sa():void 0,...v.value}),!n.prioritizePosition&&n.avoidCollisions&&Gt({...v.value}),la({...v.value,apply:({elements:g,rects:S,availableWidth:L,availableHeight:F})=>{const{width:$,height:Y}=S.reference,U=g.floating.style;U.setProperty("--radix-popper-available-width",`${L}px`),U.setProperty("--radix-popper-available-height",`${F}px`),U.setProperty("--radix-popper-anchor-width",`${$}px`),U.setProperty("--radix-popper-anchor-height",`${Y}px`)}}),s.value&&ua({element:s.value,padding:n.arrowPadding}),kl({arrowWidth:d.value,arrowHeight:u.value}),n.hideWhenDetached&&ra({strategy:"referenceHidden",...v.value})]),{floatingStyles:m,placement:k,isPositioned:x,middlewareData:b}=pa(a.anchor,r,{strategy:"fixed",placement:c,whileElementsMounted:(...g)=>na(...g,{animationFrame:n.updatePositionStrategy==="always"}),middleware:w}),P=R(()=>mt(k.value)[0]),D=R(()=>mt(k.value)[1]);so(()=>{x.value&&o("placed")});const _=R(()=>{var g;return((g=b.value.arrow)==null?void 0:g.centerOffset)!==0}),B=C("");ee(()=>{i.value&&(B.value=window.getComputedStyle(i.value).zIndex)});const z=R(()=>{var g;return((g=b.value.arrow)==null?void 0:g.x)??0}),V=R(()=>{var g;return((g=b.value.arrow)==null?void 0:g.y)??0});return wl({placedSide:P,onArrowChange:g=>s.value=g,arrowX:z,arrowY:V,shouldHideArrow:_}),(g,S)=>{var L,F,$;return O(),Ne("div",{ref_key:"floatingRef",ref:r,"data-radix-popper-content-wrapper":"",style:pn({...p(m),transform:p(x)?p(m).transform:"translate(0, -200%)",minWidth:"max-content",zIndex:B.value,"--radix-popper-transform-origin":[(L=p(b).transformOrigin)==null?void 0:L.x,(F=p(b).transformOrigin)==null?void 0:F.y].join(" "),...(($=p(b).hide)==null?void 0:$.referenceHidden)&&{visibility:"hidden",pointerEvents:"none"}})},[N(p(H),q({ref:p(l)},g.$attrs,{"as-child":n.asChild,as:g.as,"data-side":P.value,"data-align":D.value,style:{animation:p(x)?void 0:"none"}}),{default:M(()=>[A(g.$slots,"default")]),_:3},16,["as-child","as","data-side","data-align","style"])],4)}}}),xl="data-radix-vue-collection-item",[qt,bl]=Z("CollectionProvider");function Ml(e=xl){const t=C(new Map),n=C(),o=bl({collectionRef:n,itemMap:t,attrName:e}),{getItems:a}=Il(o),l=R(()=>Array.from(o.itemMap.value.values())),i=R(()=>o.itemMap.value.size);return{getItems:a,reactiveItems:l,itemMapSize:i}}const Cl=I({name:"CollectionSlot",setup(e,{slots:t}){const n=qt(),{primitiveElement:o,currentElement:a}=Dn();return j(a,()=>{n.collectionRef.value=a.value}),()=>re(Rt,{ref:o},t)}}),Ol=I({name:"CollectionItem",inheritAttrs:!1,props:{value:{validator:()=>!0}},setup(e,{slots:t,attrs:n}){const o=qt(),{primitiveElement:a,currentElement:l}=Dn();return ee(i=>{if(l.value){const r=yo(l.value);o.itemMap.value.set(r,{ref:l.value,value:e.value}),i(()=>o.itemMap.value.delete(r))}}),()=>re(Rt,{...n,[o.attrName]:"",ref:a},t)}});function Il(e){const t=e??qt();return{getItems:()=>{const n=t.collectionRef.value;if(!n)return[];const o=Array.from(n.querySelectorAll(`[${t.attrName}]`));return Array.from(t.itemMap.value.values()).sort((a,l)=>o.indexOf(a.ref)-o.indexOf(l.ref))}}}const jn=I({__name:"MenuAnchor",props:{element:{},asChild:{type:Boolean},as:{}},setup(e){const t=e;return(n,o)=>(O(),E(p(Fn),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}});function Al(){const e=C(!1);return Oe(()=>{Ge("keydown",()=>{e.value=!0},{capture:!0,passive:!0}),Ge(["pointerdown","pointermove"],()=>{e.value=!1},{capture:!0,passive:!0})}),e}const Pl=In(Al),[ot,El]=Z(["MenuRoot","MenuSub"],"MenuContext"),[$t,Bl]=Z("MenuRoot"),Nn=I({__name:"MenuRoot",props:{open:{type:Boolean,default:!1},dir:{},modal:{type:Boolean,default:!0}},emits:["update:open"],setup(e,{emit:t}){const n=e,o=t,{modal:a,dir:l}=ae(n),i=tt(l),r=_e(n,"open",o),s=C(),d=Pl();return El({open:r,onOpenChange:u=>{r.value=u},content:s,onContentChange:u=>{s.value=u}}),Bl({onClose:()=>{r.value=!1},isUsingKeyboardRef:d,dir:i,modal:a}),(u,c)=>(O(),E(p($n),null,{default:M(()=>[A(u.$slots,"default")]),_:3}))}}),Sl="rovingFocusGroup.onEntryFocus",Dl={bubbles:!1,cancelable:!0};function _l(e,t=!1){const n=X();for(const o of e)if(o===n||(o.focus({preventScroll:t}),X()!==n))return}const[ir,Rl]=Z("RovingFocusGroup"),Ll=I({__name:"RovingFocusGroup",props:{orientation:{default:void 0},dir:{},loop:{type:Boolean,default:!1},currentTabStopId:{},defaultCurrentTabStopId:{},preventScrollOnEntryFocus:{type:Boolean,default:!1},asChild:{type:Boolean},as:{}},emits:["entryFocus","update:currentTabStopId"],setup(e,{expose:t,emit:n}){const o=e,a=n,{loop:l,orientation:i,dir:r}=ae(o),s=tt(r),d=_e(o,"currentTabStopId",a,{defaultValue:o.defaultCurrentTabStopId,passive:o.currentTabStopId===void 0}),u=C(!1),c=C(!1),h=C(0),{getItems:y}=Ml();function v(m){const k=!c.value;if(m.currentTarget&&m.target===m.currentTarget&&k&&!u.value){const x=new CustomEvent(Sl,Dl);if(m.currentTarget.dispatchEvent(x),a("entryFocus",x),!x.defaultPrevented){const b=y().map(B=>B.ref).filter(B=>B.dataset.disabled!==""),P=b.find(B=>B.getAttribute("data-active")==="true"),D=b.find(B=>B.id===d.value),_=[P,D,...b].filter(Boolean);_l(_,o.preventScrollOnEntryFocus)}}c.value=!1}function w(){setTimeout(()=>{c.value=!1},1)}return t({getItems:y}),Rl({loop:l,dir:s,orientation:i,currentTabStopId:d,onItemFocus:m=>{d.value=m},onItemShiftTab:()=>{u.value=!0},onFocusableItemAdd:()=>{h.value++},onFocusableItemRemove:()=>{h.value--}}),(m,k)=>(O(),E(p(Cl),null,{default:M(()=>[N(p(H),{tabindex:u.value||h.value===0?-1:0,"data-orientation":p(i),as:m.as,"as-child":m.asChild,dir:p(s),style:{outline:"none"},onMousedown:k[0]||(k[0]=x=>c.value=!0),onMouseup:w,onFocus:v,onBlur:k[1]||(k[1]=x=>u.value=!1)},{default:M(()=>[A(m.$slots,"default")]),_:3},8,["tabindex","data-orientation","as","as-child","dir"])]),_:3}))}}),[Wn,Tl]=Z("MenuContent"),Un=I({__name:"MenuContentImpl",props:un({loop:{type:Boolean},disableOutsidePointerEvents:{type:Boolean},disableOutsideScroll:{type:Boolean},trapFocus:{type:Boolean},side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{}},{...Hn}),emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","entryFocus","openAutoFocus","closeAutoFocus","dismiss"],setup(e,{emit:t}){const n=e,o=t,a=ot(),l=$t(),{trapFocus:i,disableOutsidePointerEvents:r,loop:s}=ae(n);En(),Dt(r.value);const d=C(""),u=C(0),c=C(0),h=C(null),y=C("right"),v=C(0),w=C(null),{createCollection:m}=Ta(),{forwardRef:k,currentElement:x}=T(),b=m(x);j(x,g=>{a.onContentChange(g)});const{handleTypeaheadSearch:P}=Ua(b);wt(()=>{window.clearTimeout(u.value)});function D(g){var S,L;return y.value===((S=h.value)==null?void 0:S.side)&&fl(g,(L=h.value)==null?void 0:L.area)}async function _(g){var S;o("openAutoFocus",g),!g.defaultPrevented&&(g.preventDefault(),(S=x.value)==null||S.focus({preventScroll:!0}))}function B(g){if(g.defaultPrevented)return;const S=g.target.closest("[data-radix-menu-content]")===g.currentTarget,L=g.ctrlKey||g.altKey||g.metaKey,F=g.key.length===1,$=Pa(g,X(),x.value,{loop:s.value,arrowKeyOptions:"vertical",dir:l==null?void 0:l.dir.value,focus:!0,attributeName:"[data-radix-vue-collection-item]:not([data-disabled])"});if($)return $==null?void 0:$.focus();if(g.code==="Space"||(S&&(g.key==="Tab"&&g.preventDefault(),!L&&F&&P(g.key)),g.target!==x.value)||!dl.includes(g.key))return;g.preventDefault();const Y=b.value;Ln.includes(g.key)&&Y.reverse(),ul(Y)}function z(g){var S,L;(L=(S=g==null?void 0:g.currentTarget)==null?void 0:S.contains)!=null&&L.call(S,g.target)||(window.clearTimeout(u.value),d.value="")}function V(g){var S;if(!vt(g))return;const L=g.target,F=v.value!==g.clientX;if((S=g==null?void 0:g.currentTarget)!=null&&S.contains(L)&&F){const $=g.clientX>v.value?"right":"left";y.value=$,v.value=g.clientX}}return Tl({onItemEnter:g=>!!D(g),onItemLeave:g=>{var S;D(g)||((S=x.value)==null||S.focus(),w.value=null)},onTriggerLeave:g=>!!D(g),searchRef:d,pointerGraceTimerRef:c,onPointerGraceIntentChange:g=>{h.value=g}}),(g,S)=>(O(),E(p(zt),{"as-child":"",trapped:p(i),onMountAutoFocus:_,onUnmountAutoFocus:S[7]||(S[7]=L=>o("closeAutoFocus",L))},{default:M(()=>[N(p(Tt),{"as-child":"","disable-outside-pointer-events":p(r),onEscapeKeyDown:S[2]||(S[2]=L=>o("escapeKeyDown",L)),onPointerDownOutside:S[3]||(S[3]=L=>o("pointerDownOutside",L)),onFocusOutside:S[4]||(S[4]=L=>o("focusOutside",L)),onInteractOutside:S[5]||(S[5]=L=>o("interactOutside",L)),onDismiss:S[6]||(S[6]=L=>o("dismiss"))},{default:M(()=>[N(p(Ll),{"current-tab-stop-id":w.value,"onUpdate:currentTabStopId":S[0]||(S[0]=L=>w.value=L),"as-child":"",orientation:"vertical",dir:p(l).dir.value,loop:p(s),onEntryFocus:S[1]||(S[1]=L=>{o("entryFocus",L),p(l).isUsingKeyboardRef.value||L.preventDefault()})},{default:M(()=>[N(p(Vn),{ref:p(k),role:"menu",as:g.as,"as-child":g.asChild,"aria-orientation":"vertical","data-radix-menu-content":"","data-state":p(Tn)(p(a).open.value),dir:p(l).dir.value,side:g.side,"side-offset":g.sideOffset,align:g.align,"align-offset":g.alignOffset,"avoid-collisions":g.avoidCollisions,"collision-boundary":g.collisionBoundary,"collision-padding":g.collisionPadding,"arrow-padding":g.arrowPadding,"prioritize-position":g.prioritizePosition,sticky:g.sticky,"hide-when-detached":g.hideWhenDetached,onKeydown:B,onBlur:z,onPointermove:V},{default:M(()=>[A(g.$slots,"default")]),_:3},8,["as","as-child","data-state","dir","side","side-offset","align","align-offset","avoid-collisions","collision-boundary","collision-padding","arrow-padding","prioritize-position","sticky","hide-when-detached"])]),_:3},8,["current-tab-stop-id","dir","loop"])]),_:3},8,["disable-outside-pointer-events"])]),_:3},8,["trapped"]))}}),zl=I({inheritAttrs:!1,__name:"MenuItemImpl",props:{disabled:{type:Boolean},textValue:{},asChild:{type:Boolean},as:{}},setup(e){const t=e,n=Wn(),{forwardRef:o}=T(),a=C(!1);async function l(r){if(!r.defaultPrevented&&vt(r)){if(t.disabled)n.onItemLeave(r);else if(!n.onItemEnter(r)){const s=r.currentTarget;s==null||s.focus({preventScroll:!0})}}}async function i(r){await W(),!r.defaultPrevented&&vt(r)&&n.onItemLeave(r)}return(r,s)=>(O(),E(p(Ol),{value:{textValue:r.textValue}},{default:M(()=>[N(p(H),q({ref:p(o),role:"menuitem",tabindex:"-1"},r.$attrs,{as:r.as,"as-child":r.asChild,"data-radix-vue-collection-item":"","aria-disabled":r.disabled||void 0,"data-disabled":r.disabled?"":void 0,"data-highlighted":a.value?"":void 0,onPointermove:l,onPointerleave:i,onFocus:s[0]||(s[0]=async d=>{await W(),!(d.defaultPrevented||r.disabled)&&(a.value=!0)}),onBlur:s[1]||(s[1]=async d=>{await W(),!d.defaultPrevented&&(a.value=!1)})}),{default:M(()=>[A(r.$slots,"default")]),_:3},16,["as","as-child","aria-disabled","data-disabled","data-highlighted"])]),_:3},8,["value"]))}}),Kn=I({__name:"MenuItem",props:{disabled:{type:Boolean},textValue:{},asChild:{type:Boolean},as:{}},emits:["select"],setup(e,{emit:t}){const n=e,o=t,{forwardRef:a,currentElement:l}=T(),i=$t(),r=Wn(),s=C(!1);async function d(){const u=l.value;if(!n.disabled&&u){const c=new CustomEvent(sl,{bubbles:!0,cancelable:!0});o("select",c),await W(),c.defaultPrevented?s.value=!1:i.onClose()}}return(u,c)=>(O(),E(zl,q(n,{ref:p(a),onClick:d,onPointerdown:c[0]||(c[0]=()=>{s.value=!0}),onPointerup:c[1]||(c[1]=async h=>{var y;await W(),!h.defaultPrevented&&(s.value||(y=h.currentTarget)==null||y.click())}),onKeydown:c[2]||(c[2]=async h=>{const y=p(r).searchRef.value!=="";u.disabled||y&&h.key===" "||p(ht).includes(h.key)&&(h.currentTarget.click(),h.preventDefault())})}),{default:M(()=>[A(u.$slots,"default")]),_:3},16))}}),ql=I({__name:"MenuRootContentModal",props:{loop:{type:Boolean},side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","entryFocus","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=e,o=t,a=ke(n,o),l=ot(),{forwardRef:i,currentElement:r}=T();return _t(r),(s,d)=>(O(),E(Un,q(p(a),{ref:p(i),"trap-focus":p(l).open.value,"disable-outside-pointer-events":p(l).open.value,"disable-outside-scroll":!0,onDismiss:d[0]||(d[0]=u=>p(l).onOpenChange(!1)),onFocusOutside:d[1]||(d[1]=We(u=>o("focusOutside",u),["prevent"]))}),{default:M(()=>[A(s.$slots,"default")]),_:3},16,["trap-focus","disable-outside-pointer-events"]))}}),$l=I({__name:"MenuRootContentNonModal",props:{loop:{type:Boolean},side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","entryFocus","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=ke(e,t),o=ot();return(a,l)=>(O(),E(Un,q(p(n),{"trap-focus":!1,"disable-outside-pointer-events":!1,"disable-outside-scroll":!1,onDismiss:l[0]||(l[0]=i=>p(o).onOpenChange(!1))}),{default:M(()=>[A(a.$slots,"default")]),_:3},16))}}),Xn=I({__name:"MenuContent",props:{forceMount:{type:Boolean},loop:{type:Boolean},side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","entryFocus","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=ke(e,t),o=ot(),a=$t();return(l,i)=>(O(),E(p(nt),{present:l.forceMount||p(o).open.value},{default:M(()=>[p(a).modal.value?(O(),E(ql,G(q({key:0},{...l.$attrs,...p(n)})),{default:M(()=>[A(l.$slots,"default")]),_:3},16)):(O(),E($l,G(q({key:1},{...l.$attrs,...p(n)})),{default:M(()=>[A(l.$slots,"default")]),_:3},16))]),_:3},8,["present"]))}}),Fl=I({__name:"MenuLabel",props:{asChild:{type:Boolean},as:{default:"div"}},setup(e){const t=e;return(n,o)=>(O(),E(p(H),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),Gn=I({__name:"MenuPortal",props:{to:{},disabled:{type:Boolean},forceMount:{type:Boolean}},setup(e){const t=e;return(n,o)=>(O(),E(p(Lt),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),Zn=I({__name:"MenuSeparator",props:{asChild:{type:Boolean},as:{}},setup(e){const t=e;return(n,o)=>(O(),E(p(H),q(t,{role:"separator","aria-orientation":"horizontal"}),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),[Yn,Hl]=Z("ContextMenuRoot"),sr=I({inheritAttrs:!1,__name:"ContextMenuRoot",props:{dir:{},modal:{type:Boolean,default:!0}},emits:["update:open"],setup(e,{emit:t}){const n=e,o=t,{dir:a,modal:l}=ae(n);T();const i=tt(a),r=C(!1);return Hl({open:r,onOpenChange:s=>{r.value=s},dir:i,modal:l}),j(r,s=>{o("update:open",s)}),(s,d)=>(O(),E(p(Nn),{open:r.value,"onUpdate:open":d[0]||(d[0]=u=>r.value=u),dir:p(i),modal:p(l)},{default:M(()=>[A(s.$slots,"default")]),_:3},8,["open","dir","modal"]))}});function nn(e){return e.pointerType!=="mouse"}const cr=I({inheritAttrs:!1,__name:"ContextMenuTrigger",props:{disabled:{type:Boolean,default:!1},asChild:{type:Boolean},as:{default:"span"}},setup(e){const t=e,{disabled:n}=ae(t),{forwardRef:o}=T(),a=Yn(),l=C({x:0,y:0}),i=R(()=>({getBoundingClientRect:()=>({width:0,height:0,left:l.value.x,right:l.value.x,top:l.value.y,bottom:l.value.y,...l.value})})),r=C(0);function s(){window.clearTimeout(r.value)}function d(y){l.value={x:y.clientX,y:y.clientY},a.onOpenChange(!0)}async function u(y){n.value||(await W(),y.defaultPrevented||(s(),d(y),y.preventDefault()))}async function c(y){n.value||(await W(),nn(y)&&!y.defaultPrevented&&(s(),r.value=window.setTimeout(()=>d(y),700)))}async function h(y){n.value||(await W(),nn(y)&&!y.defaultPrevented&&s())}return(y,v)=>(O(),Ne(kt,null,[N(p(jn),{as:"template",element:i.value},null,8,["element"]),N(p(H),q({ref:p(o),as:y.as,"as-child":y.asChild,"data-state":p(a).open.value?"open":"closed","data-disabled":p(n)?"":void 0,style:{WebkitTouchCallout:"none"}},y.$attrs,{onContextmenu:u,onPointerdown:c,onPointermove:h,onPointercancel:h,onPointerup:h}),{default:M(()=>[A(y.$slots,"default")]),_:3},16,["as","as-child","data-state","data-disabled"])],64))}}),dr=I({__name:"ContextMenuPortal",props:{to:{},disabled:{type:Boolean},forceMount:{type:Boolean}},setup(e){const t=e;return(n,o)=>(O(),E(p(Gn),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),ur=I({__name:"ContextMenuContent",props:{forceMount:{type:Boolean},loop:{type:Boolean},alignOffset:{default:0},avoidCollisions:{type:Boolean,default:!0},collisionBoundary:{default:()=>[]},collisionPadding:{default:0},sticky:{default:"partial"},hideWhenDetached:{type:Boolean,default:!1},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","closeAutoFocus"],setup(e,{emit:t}){const n=ke(e,t);T();const o=Yn(),a=C(!1);return(l,i)=>(O(),E(p(Xn),q(p(n),{side:"right","side-offset":2,align:"start",style:{"--radix-context-menu-content-transform-origin":"var(--radix-popper-transform-origin)","--radix-context-menu-content-available-width":"var(--radix-popper-available-width)","--radix-context-menu-content-available-height":"var(--radix-popper-available-height)","--radix-context-menu-trigger-width":"var(--radix-popper-anchor-width)","--radix-context-menu-trigger-height":"var(--radix-popper-anchor-height)"},onCloseAutoFocus:i[0]||(i[0]=r=>{!r.defaultPrevented&&a.value&&r.preventDefault(),a.value=!1}),onInteractOutside:i[1]||(i[1]=r=>{!r.defaultPrevented&&!p(o).modal.value&&(a.value=!0)})}),{default:M(()=>[A(l.$slots,"default")]),_:3},16))}}),pr=I({__name:"ContextMenuItem",props:{disabled:{type:Boolean},textValue:{},asChild:{type:Boolean},as:{}},emits:["select"],setup(e,{emit:t}){const n=e,o=Re(t);return T(),(a,l)=>(O(),E(p(Kn),G(Q({...n,...p(o)})),{default:M(()=>[A(a.$slots,"default")]),_:3},16))}}),fr=I({__name:"ContextMenuSeparator",props:{asChild:{type:Boolean},as:{}},setup(e){const t=e;return T(),(n,o)=>(O(),E(p(Zn),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),[Qn,Vl]=Z("DropdownMenuRoot"),yr=I({__name:"DropdownMenuRoot",props:{defaultOpen:{type:Boolean},open:{type:Boolean,default:void 0},dir:{},modal:{type:Boolean,default:!0}},emits:["update:open"],setup(e,{emit:t}){const n=e,o=t;T();const a=_e(n,"open",o,{defaultValue:n.defaultOpen,passive:n.open===void 0}),l=C(),{modal:i,dir:r}=ae(n),s=tt(r);return Vl({open:a,onOpenChange:d=>{a.value=d},onOpenToggle:()=>{a.value=!a.value},triggerId:"",triggerElement:l,contentId:"",modal:i,dir:s}),(d,u)=>(O(),E(p(Nn),{open:p(a),"onUpdate:open":u[0]||(u[0]=c=>to(a)?a.value=c:null),dir:p(s),modal:p(i)},{default:M(()=>[A(d.$slots,"default",{open:p(a)})]),_:3},8,["open","dir","modal"]))}}),hr=I({__name:"DropdownMenuTrigger",props:{disabled:{type:Boolean},asChild:{type:Boolean},as:{default:"button"}},setup(e){const t=e,n=Qn(),{forwardRef:o,currentElement:a}=T();return Oe(()=>{n.triggerElement=a}),n.triggerId||(n.triggerId=ze(void 0,"radix-vue-dropdown-menu-trigger")),(l,i)=>(O(),E(p(jn),{"as-child":""},{default:M(()=>[N(p(H),{id:p(n).triggerId,ref:p(o),type:l.as==="button"?"button":void 0,"as-child":t.asChild,as:l.as,"aria-haspopup":"menu","aria-expanded":p(n).open.value,"aria-controls":p(n).open.value?p(n).contentId:void 0,"data-disabled":l.disabled?"":void 0,disabled:l.disabled,"data-state":p(n).open.value?"open":"closed",onClick:i[0]||(i[0]=async r=>{var s;!l.disabled&&r.button===0&&r.ctrlKey===!1&&((s=p(n))==null||s.onOpenToggle(),await W(),p(n).open.value&&r.preventDefault())}),onKeydown:i[1]||(i[1]=rn(r=>{l.disabled||(["Enter"," "].includes(r.key)&&p(n).onOpenToggle(),r.key==="ArrowDown"&&p(n).onOpenChange(!0),["Enter"," ","ArrowDown"].includes(r.key)&&r.preventDefault())},["enter","space","arrow-down"]))},{default:M(()=>[A(l.$slots,"default")]),_:3},8,["id","type","as-child","as","aria-expanded","aria-controls","data-disabled","disabled","data-state"])]),_:3}))}}),vr=I({__name:"DropdownMenuPortal",props:{to:{},disabled:{type:Boolean},forceMount:{type:Boolean}},setup(e){const t=e;return(n,o)=>(O(),E(p(Gn),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),mr=I({__name:"DropdownMenuContent",props:{forceMount:{type:Boolean},loop:{type:Boolean},side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","closeAutoFocus"],setup(e,{emit:t}){const n=ke(e,t);T();const o=Qn(),a=C(!1);function l(i){i.defaultPrevented||(a.value||setTimeout(()=>{var r;(r=o.triggerElement.value)==null||r.focus()},0),a.value=!1,i.preventDefault())}return o.contentId||(o.contentId=ze(void 0,"radix-vue-dropdown-menu-content")),(i,r)=>{var s;return O(),E(p(Xn),q(p(n),{id:p(o).contentId,"aria-labelledby":(s=p(o))==null?void 0:s.triggerId,style:{"--radix-dropdown-menu-content-transform-origin":"var(--radix-popper-transform-origin)","--radix-dropdown-menu-content-available-width":"var(--radix-popper-available-width)","--radix-dropdown-menu-content-available-height":"var(--radix-popper-available-height)","--radix-dropdown-menu-trigger-width":"var(--radix-popper-anchor-width)","--radix-dropdown-menu-trigger-height":"var(--radix-popper-anchor-height)"},onCloseAutoFocus:l,onInteractOutside:r[0]||(r[0]=d=>{var u;if(d.defaultPrevented)return;const c=d.detail.originalEvent,h=c.button===0&&c.ctrlKey===!0,y=c.button===2||h;(!p(o).modal.value||y)&&(a.value=!0),(u=p(o).triggerElement.value)!=null&&u.contains(d.target)&&d.preventDefault()})}),{default:M(()=>[A(i.$slots,"default")]),_:3},16,["id","aria-labelledby"])}}}),gr=I({__name:"DropdownMenuItem",props:{disabled:{type:Boolean},textValue:{},asChild:{type:Boolean},as:{}},emits:["select"],setup(e,{emit:t}){const n=e,o=Re(t);return T(),(a,l)=>(O(),E(p(Kn),G(Q({...n,...p(o)})),{default:M(()=>[A(a.$slots,"default")]),_:3},16))}}),kr=I({__name:"DropdownMenuSeparator",props:{asChild:{type:Boolean},as:{}},setup(e){const t=e;return T(),(n,o)=>(O(),E(p(Zn),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),wr=I({__name:"DropdownMenuLabel",props:{asChild:{type:Boolean},as:{}},setup(e){const t=e;return T(),(n,o)=>(O(),E(p(Fl),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),[qe,jl]=Z("PopoverRoot"),xr=I({__name:"PopoverRoot",props:{defaultOpen:{type:Boolean,default:!1},open:{type:Boolean,default:void 0},modal:{type:Boolean,default:!1}},emits:["update:open"],setup(e,{emit:t}){const n=e,o=t,{modal:a}=ae(n),l=_e(n,"open",o,{defaultValue:n.defaultOpen,passive:n.open===void 0}),i=C(),r=C(!1);return jl({contentId:"",modal:a,open:l,onOpenChange:s=>{l.value=s},onOpenToggle:()=>{l.value=!l.value},triggerElement:i,hasCustomAnchor:r}),(s,d)=>(O(),E(p($n),null,{default:M(()=>[A(s.$slots,"default",{open:p(l)})]),_:3}))}}),br=I({__name:"PopoverTrigger",props:{asChild:{type:Boolean},as:{default:"button"}},setup(e){const t=e,n=qe(),{forwardRef:o,currentElement:a}=T();return Oe(()=>{n.triggerElement.value=a.value}),(l,i)=>(O(),E(lo(p(n).hasCustomAnchor.value?p(H):p(Fn)),{"as-child":""},{default:M(()=>[N(p(H),{ref:p(o),type:l.as==="button"?"button":void 0,"aria-haspopup":"dialog","aria-expanded":p(n).open.value,"aria-controls":p(n).contentId,"data-state":p(n).open.value?"open":"closed",as:l.as,"as-child":t.asChild,onClick:p(n).onOpenToggle},{default:M(()=>[A(l.$slots,"default")]),_:3},8,["type","aria-expanded","aria-controls","data-state","as","as-child","onClick"])]),_:3}))}}),Mr=I({__name:"PopoverPortal",props:{to:{},disabled:{type:Boolean},forceMount:{type:Boolean}},setup(e){const t=e;return(n,o)=>(O(),E(p(Lt),G(Q(t)),{default:M(()=>[A(n.$slots,"default")]),_:3},16))}}),Jn=I({__name:"PopoverContentImpl",props:{trapFocus:{type:Boolean},side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{},disableOutsidePointerEvents:{type:Boolean}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=e,o=t,a=Bn(n),{forwardRef:l}=T(),i=qe();return En(),(r,s)=>(O(),E(p(zt),{"as-child":"",loop:"",trapped:r.trapFocus,onMountAutoFocus:s[5]||(s[5]=d=>o("openAutoFocus",d)),onUnmountAutoFocus:s[6]||(s[6]=d=>o("closeAutoFocus",d))},{default:M(()=>[N(p(Tt),{"as-child":"","disable-outside-pointer-events":r.disableOutsidePointerEvents,onPointerDownOutside:s[0]||(s[0]=d=>o("pointerDownOutside",d)),onInteractOutside:s[1]||(s[1]=d=>o("interactOutside",d)),onEscapeKeyDown:s[2]||(s[2]=d=>o("escapeKeyDown",d)),onFocusOutside:s[3]||(s[3]=d=>o("focusOutside",d)),onDismiss:s[4]||(s[4]=d=>p(i).onOpenChange(!1))},{default:M(()=>[N(p(Vn),q(p(a),{id:p(i).contentId,ref:p(l),"data-state":p(i).open.value?"open":"closed",role:"dialog",style:{"--radix-popover-content-transform-origin":"var(--radix-popper-transform-origin)","--radix-popover-content-available-width":"var(--radix-popper-available-width)","--radix-popover-content-available-height":"var(--radix-popper-available-height)","--radix-popover-trigger-width":"var(--radix-popper-anchor-width)","--radix-popover-trigger-height":"var(--radix-popper-anchor-height)"}}),{default:M(()=>[A(r.$slots,"default")]),_:3},16,["id","data-state"])]),_:3},8,["disable-outside-pointer-events"])]),_:3},8,["trapped"]))}}),Nl=I({__name:"PopoverContentModal",props:{trapFocus:{type:Boolean},side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{},disableOutsidePointerEvents:{type:Boolean}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=e,o=t,a=qe(),l=C(!1);Dt(!0);const i=ke(n,o),{forwardRef:r,currentElement:s}=T();return _t(s),(d,u)=>(O(),E(Jn,q(p(i),{ref:p(r),"trap-focus":p(a).open.value,"disable-outside-pointer-events":"",onCloseAutoFocus:u[0]||(u[0]=We(c=>{var h;o("closeAutoFocus",c),l.value||(h=p(a).triggerElement.value)==null||h.focus()},["prevent"])),onPointerDownOutside:u[1]||(u[1]=c=>{o("pointerDownOutside",c);const h=c.detail.originalEvent,y=h.button===0&&h.ctrlKey===!0,v=h.button===2||y;l.value=v}),onFocusOutside:u[2]||(u[2]=We(()=>{},["prevent"]))}),{default:M(()=>[A(d.$slots,"default")]),_:3},16,["trap-focus"]))}}),Wl=I({__name:"PopoverContentNonModal",props:{trapFocus:{type:Boolean},side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{},disableOutsidePointerEvents:{type:Boolean}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=e,o=t,a=qe(),l=C(!1),i=C(!1),r=ke(n,o);return(s,d)=>(O(),E(Jn,q(p(r),{"trap-focus":!1,"disable-outside-pointer-events":!1,onCloseAutoFocus:d[0]||(d[0]=u=>{var c;o("closeAutoFocus",u),u.defaultPrevented||(l.value||(c=p(a).triggerElement.value)==null||c.focus(),u.preventDefault()),l.value=!1,i.value=!1}),onInteractOutside:d[1]||(d[1]=async u=>{var c;o("interactOutside",u),u.defaultPrevented||(l.value=!0,u.detail.originalEvent.type==="pointerdown"&&(i.value=!0));const h=u.target;(c=p(a).triggerElement.value)!=null&&c.contains(h)&&u.preventDefault(),u.detail.originalEvent.type==="focusin"&&i.value&&u.preventDefault()})}),{default:M(()=>[A(s.$slots,"default")]),_:3},16))}}),Cr=I({__name:"PopoverContent",props:{forceMount:{type:Boolean},trapFocus:{type:Boolean},side:{},sideOffset:{},align:{},alignOffset:{},avoidCollisions:{type:Boolean},collisionBoundary:{},collisionPadding:{},arrowPadding:{},sticky:{},hideWhenDetached:{type:Boolean},updatePositionStrategy:{},prioritizePosition:{type:Boolean},asChild:{type:Boolean},as:{},disableOutsidePointerEvents:{type:Boolean}},emits:["escapeKeyDown","pointerDownOutside","focusOutside","interactOutside","openAutoFocus","closeAutoFocus"],setup(e,{emit:t}){const n=e,o=t,a=qe(),l=ke(n,o),{forwardRef:i}=T();return a.contentId||(a.contentId=ze(void 0,"radix-vue-popover-content")),(r,s)=>(O(),E(p(nt),{present:r.forceMount||p(a).open.value},{default:M(()=>[p(a).modal.value?(O(),E(Nl,q({key:0},p(l),{ref:p(i)}),{default:M(()=>[A(r.$slots,"default")]),_:3},16)):(O(),E(Wl,q({key:1},p(l),{ref:p(i)}),{default:M(()=>[A(r.$slots,"default")]),_:3},16))]),_:3},8,["present"]))}});function Ul(){if(typeof matchMedia=="function")return matchMedia("(pointer:coarse)").matches?"coarse":"fine"}Ul();const Kl=["name","disabled","required","value","checked","data-state","data-disabled"],[Xl,Gl]=Z("SwitchRoot"),Or=I({__name:"SwitchRoot",props:{defaultChecked:{type:Boolean},checked:{type:Boolean,default:void 0},disabled:{type:Boolean},required:{type:Boolean},name:{},id:{},value:{default:"on"},asChild:{type:Boolean},as:{default:"button"}},emits:["update:checked"],setup(e,{emit:t}){const n=e,o=t,{disabled:a}=ae(n),l=_e(n,"checked",o,{defaultValue:n.defaultChecked,passive:n.checked===void 0});function i(){a.value||(l.value=!l.value)}const{forwardRef:r,currentElement:s}=T(),d=za(s),u=R(()=>{var c;return n.id&&s.value?(c=document.querySelector(`[for="${n.id}"]`))==null?void 0:c.innerText:void 0});return Gl({checked:l,toggleCheck:i,disabled:a}),(c,h)=>(O(),Ne(kt,null,[N(p(H),q(c.$attrs,{id:c.id,ref:p(r),role:"switch",type:c.as==="button"?"button":void 0,value:c.value,"aria-label":c.$attrs["aria-label"]||u.value,"aria-checked":p(l),"aria-required":c.required,"data-state":p(l)?"checked":"unchecked","data-disabled":p(a)?"":void 0,"as-child":c.asChild,as:c.as,disabled:p(a),onClick:i,onKeydown:rn(We(i,["prevent"]),["enter"])}),{default:M(()=>[A(c.$slots,"default",{checked:p(l)})]),_:3},16,["id","type","value","aria-label","aria-checked","aria-required","data-state","data-disabled","as-child","as","disabled","onKeydown"]),p(d)?(O(),Ne("input",{key:0,type:"checkbox",name:c.name,tabindex:"-1","aria-hidden":"true",disabled:p(a),required:c.required,value:c.value,checked:!!p(l),"data-state":p(l)?"checked":"unchecked","data-disabled":p(a)?"":void 0,style:{transform:"translateX(-100%)",position:"absolute",pointerEvents:"none",opacity:0,margin:0}},null,8,Kl)):gt("",!0)],64))}}),Ir=I({__name:"SwitchThumb",props:{asChild:{type:Boolean},as:{default:"span"}},setup(e){const t=Xl();return T(),(n,o)=>{var a;return O(),E(p(H),{"data-state":(a=p(t).checked)!=null&&a.value?"checked":"unchecked","data-disabled":p(t).disabled.value?"":void 0,"as-child":n.asChild,as:n.as},{default:M(()=>[A(n.$slots,"default")]),_:3},8,["data-state","data-disabled","as-child","as"])}}});/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Zl=e=>e.replace(/([a-z0-9])([A-Z])/g,"$1-$2").toLowerCase();/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */var je={xmlns:"http://www.w3.org/2000/svg",width:24,height:24,viewBox:"0 0 24 24",fill:"none",stroke:"currentColor","stroke-width":2,"stroke-linecap":"round","stroke-linejoin":"round"};/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Yl=({size:e,strokeWidth:t=2,absoluteStrokeWidth:n,color:o,iconNode:a,name:l,class:i,...r},{slots:s})=>re("svg",{...je,width:e||je.width,height:e||je.height,stroke:o||je.stroke,"stroke-width":n?Number(t)*24/Number(e):t,class:["lucide",`lucide-${Zl(l??"icon")}`],...r},[...a.map(d=>re(...d)),...s.default?[s.default()]:[]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const f=(e,t)=>(n,{slots:o})=>re(Yl,{...n,iconNode:t,name:e},o);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ar=f("ActivityIcon",[["path",{d:"M22 12h-2.48a2 2 0 0 0-1.93 1.46l-2.35 8.36a.25.25 0 0 1-.48 0L9.24 2.18a.25.25 0 0 0-.48 0l-2.35 8.36A2 2 0 0 1 4.49 12H2",key:"169zse"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Pr=f("ArchiveRestoreIcon",[["rect",{width:"20",height:"5",x:"2",y:"3",rx:"1",key:"1wp1u1"}],["path",{d:"M4 8v11a2 2 0 0 0 2 2h2",key:"tvwodi"}],["path",{d:"M20 8v11a2 2 0 0 1-2 2h-2",key:"1gkqxj"}],["path",{d:"m9 15 3-3 3 3",key:"1pd0qc"}],["path",{d:"M12 12v9",key:"192myk"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Er=f("ArchiveIcon",[["rect",{width:"20",height:"5",x:"2",y:"3",rx:"1",key:"1wp1u1"}],["path",{d:"M4 8v11a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8",key:"1s80jp"}],["path",{d:"M10 12h4",key:"a56b0p"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Br=f("ArrowDownLeftIcon",[["path",{d:"M17 7 7 17",key:"15tmo1"}],["path",{d:"M17 17H7V7",key:"1org7z"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Sr=f("ArrowDownToLineIcon",[["path",{d:"M12 17V3",key:"1cwfxf"}],["path",{d:"m6 11 6 6 6-6",key:"12ii2o"}],["path",{d:"M19 21H5",key:"150jfl"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Dr=f("ArrowDownIcon",[["path",{d:"M12 5v14",key:"s699le"}],["path",{d:"m19 12-7 7-7-7",key:"1idqje"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const _r=f("ArrowLeftRightIcon",[["path",{d:"M8 3 4 7l4 4",key:"9rb6wj"}],["path",{d:"M4 7h16",key:"6tx8e3"}],["path",{d:"m16 21 4-4-4-4",key:"siv7j2"}],["path",{d:"M20 17H4",key:"h6l3hr"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Rr=f("ArrowLeftIcon",[["path",{d:"m12 19-7-7 7-7",key:"1l729n"}],["path",{d:"M19 12H5",key:"x3x0zl"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Lr=f("ArrowRightLeftIcon",[["path",{d:"m16 3 4 4-4 4",key:"1x1c3m"}],["path",{d:"M20 7H4",key:"zbl0bi"}],["path",{d:"m8 21-4-4 4-4",key:"h9nckh"}],["path",{d:"M4 17h16",key:"g4d7ey"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Tr=f("ArrowRightIcon",[["path",{d:"M5 12h14",key:"1ays0h"}],["path",{d:"m12 5 7 7-7 7",key:"xquz4c"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const zr=f("ArrowUpDownIcon",[["path",{d:"m21 16-4 4-4-4",key:"f6ql7i"}],["path",{d:"M17 20V4",key:"1ejh1v"}],["path",{d:"m3 8 4-4 4 4",key:"11wl7u"}],["path",{d:"M7 4v16",key:"1glfcx"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const qr=f("ArrowUpRightIcon",[["path",{d:"M7 7h10v10",key:"1tivn9"}],["path",{d:"M7 17 17 7",key:"1vkiza"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const $r=f("ArrowUpToLineIcon",[["path",{d:"M5 3h14",key:"7usisc"}],["path",{d:"m18 13-6-6-6 6",key:"1kf1n9"}],["path",{d:"M12 7v14",key:"1akyts"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Fr=f("ArrowUpIcon",[["path",{d:"m5 12 7-7 7 7",key:"hav0vg"}],["path",{d:"M12 19V5",key:"x0mq9r"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Hr=f("BanIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["path",{d:"m4.9 4.9 14.2 14.2",key:"1m5liu"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Vr=f("BellMinusIcon",[["path",{d:"M18.4 12c.8 3.8 2.6 5 2.6 5H3s3-2 3-9c0-3.3 2.7-6 6-6 1.8 0 3.4.8 4.5 2",key:"eck70s"}],["path",{d:"M10.3 21a1.94 1.94 0 0 0 3.4 0",key:"qgo35s"}],["path",{d:"M15 8h6",key:"8ybuxh"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const jr=f("BellOffIcon",[["path",{d:"M8.7 3A6 6 0 0 1 18 8a21.3 21.3 0 0 0 .6 5",key:"o7mx20"}],["path",{d:"M17 17H3s3-2 3-9a4.67 4.67 0 0 1 .3-1.7",key:"16f1lm"}],["path",{d:"M10.3 21a1.94 1.94 0 0 0 3.4 0",key:"qgo35s"}],["path",{d:"m2 2 20 20",key:"1ooewy"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Nr=f("BellRingIcon",[["path",{d:"M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9",key:"1qo2s2"}],["path",{d:"M10.3 21a1.94 1.94 0 0 0 3.4 0",key:"qgo35s"}],["path",{d:"M4 2C2.8 3.7 2 5.7 2 8",key:"tap9e0"}],["path",{d:"M22 8c0-2.3-.8-4.3-2-6",key:"5bb3ad"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Wr=f("BellIcon",[["path",{d:"M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9",key:"1qo2s2"}],["path",{d:"M10.3 21a1.94 1.94 0 0 0 3.4 0",key:"qgo35s"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ur=f("BookCheckIcon",[["path",{d:"M4 19.5v-15A2.5 2.5 0 0 1 6.5 2H19a1 1 0 0 1 1 1v18a1 1 0 0 1-1 1H6.5a1 1 0 0 1 0-5H20",key:"k3hazp"}],["path",{d:"m9 9.5 2 2 4-4",key:"1dth82"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Kr=f("BookOpenIcon",[["path",{d:"M12 7v14",key:"1akyts"}],["path",{d:"M3 18a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h5a4 4 0 0 1 4 4 4 4 0 0 1 4-4h5a1 1 0 0 1 1 1v13a1 1 0 0 1-1 1h-6a3 3 0 0 0-3 3 3 3 0 0 0-3-3z",key:"ruj8y"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Xr=f("BotIcon",[["path",{d:"M12 8V4H8",key:"hb8ula"}],["rect",{width:"16",height:"12",x:"4",y:"8",rx:"2",key:"enze0r"}],["path",{d:"M2 14h2",key:"vft8re"}],["path",{d:"M20 14h2",key:"4cs60a"}],["path",{d:"M15 13v2",key:"1xurst"}],["path",{d:"M9 13v2",key:"rq6x2g"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Gr=f("BrainIcon",[["path",{d:"M12 5a3 3 0 1 0-5.997.125 4 4 0 0 0-2.526 5.77 4 4 0 0 0 .556 6.588A4 4 0 1 0 12 18Z",key:"l5xja"}],["path",{d:"M12 5a3 3 0 1 1 5.997.125 4 4 0 0 1 2.526 5.77 4 4 0 0 1-.556 6.588A4 4 0 1 1 12 18Z",key:"ep3f8r"}],["path",{d:"M15 13a4.5 4.5 0 0 1-3-4 4.5 4.5 0 0 1-3 4",key:"1p4c4q"}],["path",{d:"M17.599 6.5a3 3 0 0 0 .399-1.375",key:"tmeiqw"}],["path",{d:"M6.003 5.125A3 3 0 0 0 6.401 6.5",key:"105sqy"}],["path",{d:"M3.477 10.896a4 4 0 0 1 .585-.396",key:"ql3yin"}],["path",{d:"M19.938 10.5a4 4 0 0 1 .585.396",key:"1qfode"}],["path",{d:"M6 18a4 4 0 0 1-1.967-.516",key:"2e4loj"}],["path",{d:"M19.967 17.484A4 4 0 0 1 18 18",key:"159ez6"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Zr=f("ChartLineIcon",[["path",{d:"M3 3v16a2 2 0 0 0 2 2h16",key:"c24i48"}],["path",{d:"m19 9-5 5-4-4-3 3",key:"2osh9i"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Yr=f("CheckCheckIcon",[["path",{d:"M18 6 7 17l-5-5",key:"116fxf"}],["path",{d:"m22 10-7.5 7.5L13 16",key:"ke71qq"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Qr=f("CheckIcon",[["path",{d:"M20 6 9 17l-5-5",key:"1gmf2c"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Jr=f("ChevronDownIcon",[["path",{d:"m6 9 6 6 6-6",key:"qrunsl"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ei=f("ChevronLeftIcon",[["path",{d:"m15 18-6-6 6-6",key:"1wnfg3"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ti=f("ChevronRightIcon",[["path",{d:"m9 18 6-6-6-6",key:"mthhwq"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ni=f("ChevronUpIcon",[["path",{d:"m18 15-6-6-6 6",key:"153udz"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const oi=f("ChevronsRightIcon",[["path",{d:"m6 17 5-5-5-5",key:"xnjwq"}],["path",{d:"m13 17 5-5-5-5",key:"17xmmf"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ai=f("ChevronsUpDownIcon",[["path",{d:"m7 15 5 5 5-5",key:"1hf1tw"}],["path",{d:"m7 9 5-5 5 5",key:"sgt6xg"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const li=f("CircleAlertIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["line",{x1:"12",x2:"12",y1:"8",y2:"12",key:"1pkeuh"}],["line",{x1:"12",x2:"12.01",y1:"16",y2:"16",key:"4dfq90"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ri=f("CircleArrowUpIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["path",{d:"m16 12-4-4-4 4",key:"177agl"}],["path",{d:"M12 16V8",key:"1sbj14"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ii=f("CircleCheckIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["path",{d:"m9 12 2 2 4-4",key:"dzmm74"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const si=f("CircleDotIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["circle",{cx:"12",cy:"12",r:"1",key:"41hilf"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ci=f("CircleHelpIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["path",{d:"M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3",key:"1u773s"}],["path",{d:"M12 17h.01",key:"p32p05"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const di=f("CircleOffIcon",[["path",{d:"m2 2 20 20",key:"1ooewy"}],["path",{d:"M8.35 2.69A10 10 0 0 1 21.3 15.65",key:"1pfsoa"}],["path",{d:"M19.08 19.08A10 10 0 1 1 4.92 4.92",key:"1ablyi"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ui=f("CirclePauseIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["line",{x1:"10",x2:"10",y1:"15",y2:"9",key:"c1nkhi"}],["line",{x1:"14",x2:"14",y1:"15",y2:"9",key:"h65svq"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const pi=f("CirclePlayIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["polygon",{points:"10 8 16 12 10 16 10 8",key:"1cimsy"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const fi=f("CircleSlashIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["line",{x1:"9",x2:"15",y1:"15",y2:"9",key:"1dfufj"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const yi=f("CircleXIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["path",{d:"m15 9-6 6",key:"1uzhvr"}],["path",{d:"m9 9 6 6",key:"z0biqf"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const hi=f("CircleIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const vi=f("ClipboardCheckIcon",[["rect",{width:"8",height:"4",x:"8",y:"2",rx:"1",ry:"1",key:"tgr4d6"}],["path",{d:"M16 4h2a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h2",key:"116196"}],["path",{d:"m9 14 2 2 4-4",key:"df797q"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const mi=f("ClipboardCopyIcon",[["rect",{width:"8",height:"4",x:"8",y:"2",rx:"1",ry:"1",key:"tgr4d6"}],["path",{d:"M8 4H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-2",key:"4jdomd"}],["path",{d:"M16 4h2a2 2 0 0 1 2 2v4",key:"3hqy98"}],["path",{d:"M21 14H11",key:"1bme5i"}],["path",{d:"m15 10-4 4 4 4",key:"5dvupr"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const gi=f("ClipboardPasteIcon",[["path",{d:"M15 2H9a1 1 0 0 0-1 1v2c0 .6.4 1 1 1h6c.6 0 1-.4 1-1V3c0-.6-.4-1-1-1Z",key:"1pp7kr"}],["path",{d:"M8 4H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2M16 4h2a2 2 0 0 1 2 2v2M11 14h10",key:"2ik1ml"}],["path",{d:"m17 10 4 4-4 4",key:"vp2hj1"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ki=f("Clock3Icon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["polyline",{points:"12 6 12 12 16.5 12",key:"1aq6pp"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const wi=f("ClockIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["polyline",{points:"12 6 12 12 16 14",key:"68esgv"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const xi=f("CloudOffIcon",[["path",{d:"m2 2 20 20",key:"1ooewy"}],["path",{d:"M5.782 5.782A7 7 0 0 0 9 19h8.5a4.5 4.5 0 0 0 1.307-.193",key:"yfwify"}],["path",{d:"M21.532 16.5A4.5 4.5 0 0 0 17.5 10h-1.79A7.008 7.008 0 0 0 10 5.07",key:"jlfiyv"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const bi=f("CloudUploadIcon",[["path",{d:"M12 13v8",key:"1l5pq0"}],["path",{d:"M4 14.899A7 7 0 1 1 15.71 8h1.79a4.5 4.5 0 0 1 2.5 8.242",key:"1pljnt"}],["path",{d:"m8 17 4-4 4 4",key:"1quai1"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Mi=f("Columns2Icon",[["rect",{width:"18",height:"18",x:"3",y:"3",rx:"2",key:"afitv7"}],["path",{d:"M12 3v18",key:"108xh3"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ci=f("CopyIcon",[["rect",{width:"14",height:"14",x:"8",y:"8",rx:"2",ry:"2",key:"17jyea"}],["path",{d:"M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2",key:"zix9uf"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Oi=f("CornerDownLeftIcon",[["polyline",{points:"9 10 4 15 9 20",key:"r3jprv"}],["path",{d:"M20 4v7a4 4 0 0 1-4 4H4",key:"6o5b7l"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ii=f("CornerUpLeftIcon",[["polyline",{points:"9 14 4 9 9 4",key:"881910"}],["path",{d:"M20 20v-7a4 4 0 0 0-4-4H4",key:"1nkjon"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ai=f("CornerUpRightIcon",[["polyline",{points:"15 14 20 9 15 4",key:"1tbx3s"}],["path",{d:"M4 20v-7a4 4 0 0 1 4-4h12",key:"1lu4f8"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Pi=f("CpuIcon",[["rect",{width:"16",height:"16",x:"4",y:"4",rx:"2",key:"14l7u7"}],["rect",{width:"6",height:"6",x:"9",y:"9",rx:"1",key:"5aljv4"}],["path",{d:"M15 2v2",key:"13l42r"}],["path",{d:"M15 20v2",key:"15mkzm"}],["path",{d:"M2 15h2",key:"1gxd5l"}],["path",{d:"M2 9h2",key:"1bbxkp"}],["path",{d:"M20 15h2",key:"19e6y8"}],["path",{d:"M20 9h2",key:"19tzq7"}],["path",{d:"M9 2v2",key:"165o2o"}],["path",{d:"M9 20v2",key:"i2bqo8"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ei=f("CrownIcon",[["path",{d:"M11.562 3.266a.5.5 0 0 1 .876 0L15.39 8.87a1 1 0 0 0 1.516.294L21.183 5.5a.5.5 0 0 1 .798.519l-2.834 10.246a1 1 0 0 1-.956.734H5.81a1 1 0 0 1-.957-.734L2.02 6.02a.5.5 0 0 1 .798-.519l4.276 3.664a1 1 0 0 0 1.516-.294z",key:"1vdc57"}],["path",{d:"M5 21h14",key:"11awu3"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Bi=f("DatabaseIcon",[["ellipse",{cx:"12",cy:"5",rx:"9",ry:"3",key:"msslwz"}],["path",{d:"M3 5V19A9 3 0 0 0 21 19V5",key:"1wlel7"}],["path",{d:"M3 12A9 3 0 0 0 21 12",key:"mv7ke4"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Si=f("DownloadIcon",[["path",{d:"M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4",key:"ih7n3h"}],["polyline",{points:"7 10 12 15 17 10",key:"2ggqvy"}],["line",{x1:"12",x2:"12",y1:"15",y2:"3",key:"1vk2je"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Di=f("EllipsisIcon",[["circle",{cx:"12",cy:"12",r:"1",key:"41hilf"}],["circle",{cx:"19",cy:"12",r:"1",key:"1wjl8i"}],["circle",{cx:"5",cy:"12",r:"1",key:"1pcz8c"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const _i=f("ExternalLinkIcon",[["path",{d:"M15 3h6v6",key:"1q9fwt"}],["path",{d:"M10 14 21 3",key:"gplh6r"}],["path",{d:"M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6",key:"a6xqqp"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ri=f("EyeOffIcon",[["path",{d:"M10.733 5.076a10.744 10.744 0 0 1 11.205 6.575 1 1 0 0 1 0 .696 10.747 10.747 0 0 1-1.444 2.49",key:"ct8e1f"}],["path",{d:"M14.084 14.158a3 3 0 0 1-4.242-4.242",key:"151rxh"}],["path",{d:"M17.479 17.499a10.75 10.75 0 0 1-15.417-5.151 1 1 0 0 1 0-.696 10.75 10.75 0 0 1 4.446-5.143",key:"13bj9a"}],["path",{d:"m2 2 20 20",key:"1ooewy"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Li=f("EyeIcon",[["path",{d:"M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0",key:"1nclc0"}],["circle",{cx:"12",cy:"12",r:"3",key:"1v7zrd"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ti=f("FileCheckIcon",[["path",{d:"M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z",key:"1rqfz7"}],["path",{d:"M14 2v4a2 2 0 0 0 2 2h4",key:"tnqrlb"}],["path",{d:"m9 15 2 2 4-4",key:"1grp1n"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const zi=f("FileCode2Icon",[["path",{d:"M4 22h14a2 2 0 0 0 2-2V7l-5-5H6a2 2 0 0 0-2 2v4",key:"1pf5j1"}],["path",{d:"M14 2v4a2 2 0 0 0 2 2h4",key:"tnqrlb"}],["path",{d:"m5 12-3 3 3 3",key:"oke12k"}],["path",{d:"m9 18 3-3-3-3",key:"112psh"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const qi=f("FileCodeIcon",[["path",{d:"M10 12.5 8 15l2 2.5",key:"1tg20x"}],["path",{d:"m14 12.5 2 2.5-2 2.5",key:"yinavb"}],["path",{d:"M14 2v4a2 2 0 0 0 2 2h4",key:"tnqrlb"}],["path",{d:"M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7z",key:"1mlx9k"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const $i=f("FileDownIcon",[["path",{d:"M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z",key:"1rqfz7"}],["path",{d:"M14 2v4a2 2 0 0 0 2 2h4",key:"tnqrlb"}],["path",{d:"M12 18v-6",key:"17g6i2"}],["path",{d:"m9 15 3 3 3-3",key:"1npd3o"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Fi=f("FileTextIcon",[["path",{d:"M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z",key:"1rqfz7"}],["path",{d:"M14 2v4a2 2 0 0 0 2 2h4",key:"tnqrlb"}],["path",{d:"M10 9H8",key:"b1mrlr"}],["path",{d:"M16 13H8",key:"t4e002"}],["path",{d:"M16 17H8",key:"z1uh3a"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Hi=f("FileXIcon",[["path",{d:"M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z",key:"1rqfz7"}],["path",{d:"M14 2v4a2 2 0 0 0 2 2h4",key:"tnqrlb"}],["path",{d:"m14.5 12.5-5 5",key:"b62r18"}],["path",{d:"m9.5 12.5 5 5",key:"1rk7el"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Vi=f("FlameIcon",[["path",{d:"M8.5 14.5A2.5 2.5 0 0 0 11 12c0-1.38-.5-2-1-3-1.072-2.143-.224-4.054 2-6 .5 2.5 2 4.9 4 6.5 2 1.6 3 3.5 3 5.5a7 7 0 1 1-14 0c0-1.153.433-2.294 1-3a2.5 2.5 0 0 0 2.5 2.5z",key:"96xj49"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ji=f("FolderGit2Icon",[["path",{d:"M9 20H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h3.9a2 2 0 0 1 1.69.9l.81 1.2a2 2 0 0 0 1.67.9H20a2 2 0 0 1 2 2v5",key:"1w6njk"}],["circle",{cx:"13",cy:"12",r:"2",key:"1j92g6"}],["path",{d:"M18 19c-2.8 0-5-2.2-5-5v8",key:"pkpw2h"}],["circle",{cx:"20",cy:"19",r:"2",key:"1obnsp"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ni=f("GaugeIcon",[["path",{d:"m12 14 4-4",key:"9kzdfg"}],["path",{d:"M3.34 19a10 10 0 1 1 17.32 0",key:"19p75a"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Wi=f("GitBranchIcon",[["line",{x1:"6",x2:"6",y1:"3",y2:"15",key:"17qcm7"}],["circle",{cx:"18",cy:"6",r:"3",key:"1h7g24"}],["circle",{cx:"6",cy:"18",r:"3",key:"fqmcym"}],["path",{d:"M18 9a9 9 0 0 1-9 9",key:"n2h4wq"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ui=f("GitCommitHorizontalIcon",[["circle",{cx:"12",cy:"12",r:"3",key:"1v7zrd"}],["line",{x1:"3",x2:"9",y1:"12",y2:"12",key:"1dyftd"}],["line",{x1:"15",x2:"21",y1:"12",y2:"12",key:"oup4p8"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ki=f("GitCompareArrowsIcon",[["circle",{cx:"5",cy:"6",r:"3",key:"1qnov2"}],["path",{d:"M12 6h5a2 2 0 0 1 2 2v7",key:"1yj91y"}],["path",{d:"m15 9-3-3 3-3",key:"1lwv8l"}],["circle",{cx:"19",cy:"18",r:"3",key:"1qljk2"}],["path",{d:"M12 18H7a2 2 0 0 1-2-2V9",key:"16sdep"}],["path",{d:"m9 15 3 3-3 3",key:"1m3kbl"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Xi=f("GitMergeIcon",[["circle",{cx:"18",cy:"18",r:"3",key:"1xkwt0"}],["circle",{cx:"6",cy:"6",r:"3",key:"1lh9wr"}],["path",{d:"M6 21V9a9 9 0 0 0 9 9",key:"7kw0sc"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Gi=f("GithubIcon",[["path",{d:"M15 22v-4a4.8 4.8 0 0 0-1-3.5c3 0 6-2 6-5.5.08-1.25-.27-2.48-1-3.5.28-1.15.28-2.35 0-3.5 0 0-1 0-3 1.5-2.64-.5-5.36-.5-8 0C6 2 5 2 5 2c-.3 1.15-.3 2.35 0 3.5A5.403 5.403 0 0 0 4 9c0 3.5 3 5.5 6 5.5-.39.49-.68 1.05-.85 1.65-.17.6-.22 1.23-.15 1.85v4",key:"tonef"}],["path",{d:"M9 18c-4.51 2-5-2-7-2",key:"9comsn"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Zi=f("GripVerticalIcon",[["circle",{cx:"9",cy:"12",r:"1",key:"1vctgf"}],["circle",{cx:"9",cy:"5",r:"1",key:"hp0tcf"}],["circle",{cx:"9",cy:"19",r:"1",key:"fkjjf6"}],["circle",{cx:"15",cy:"12",r:"1",key:"1tmaij"}],["circle",{cx:"15",cy:"5",r:"1",key:"19l28e"}],["circle",{cx:"15",cy:"19",r:"1",key:"f4zoj3"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Yi=f("HandIcon",[["path",{d:"M18 11V6a2 2 0 0 0-2-2a2 2 0 0 0-2 2",key:"1fvzgz"}],["path",{d:"M14 10V4a2 2 0 0 0-2-2a2 2 0 0 0-2 2v2",key:"1kc0my"}],["path",{d:"M10 10.5V6a2 2 0 0 0-2-2a2 2 0 0 0-2 2v8",key:"10h0bg"}],["path",{d:"M18 8a2 2 0 1 1 4 0v6a8 8 0 0 1-8 8h-2c-2.8 0-4.5-.86-5.99-2.34l-3.6-3.6a2 2 0 0 1 2.83-2.82L7 15",key:"1s1gnw"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Qi=f("HashIcon",[["line",{x1:"4",x2:"20",y1:"9",y2:"9",key:"4lhtct"}],["line",{x1:"4",x2:"20",y1:"15",y2:"15",key:"vyu0kd"}],["line",{x1:"10",x2:"8",y1:"3",y2:"21",key:"1ggp8o"}],["line",{x1:"16",x2:"14",y1:"3",y2:"21",key:"weycgp"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ji=f("HistoryIcon",[["path",{d:"M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8",key:"1357e3"}],["path",{d:"M3 3v5h5",key:"1xhq8a"}],["path",{d:"M12 7v5l4 2",key:"1fdv2h"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const es=f("HourglassIcon",[["path",{d:"M5 22h14",key:"ehvnwv"}],["path",{d:"M5 2h14",key:"pdyrp9"}],["path",{d:"M17 22v-4.172a2 2 0 0 0-.586-1.414L12 12l-4.414 4.414A2 2 0 0 0 7 17.828V22",key:"1d314k"}],["path",{d:"M7 2v4.172a2 2 0 0 0 .586 1.414L12 12l4.414-4.414A2 2 0 0 0 17 6.172V2",key:"1vvvr6"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ts=f("HouseIcon",[["path",{d:"M15 21v-8a1 1 0 0 0-1-1h-4a1 1 0 0 0-1 1v8",key:"5wwlr5"}],["path",{d:"M3 10a2 2 0 0 1 .709-1.528l7-5.999a2 2 0 0 1 2.582 0l7 5.999A2 2 0 0 1 21 10v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z",key:"1d0kgt"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ns=f("ImageOffIcon",[["line",{x1:"2",x2:"22",y1:"2",y2:"22",key:"a6p6uj"}],["path",{d:"M10.41 10.41a2 2 0 1 1-2.83-2.83",key:"1bzlo9"}],["line",{x1:"13.5",x2:"6",y1:"13.5",y2:"21",key:"1q0aeu"}],["line",{x1:"18",x2:"21",y1:"12",y2:"15",key:"5mozeu"}],["path",{d:"M3.59 3.59A1.99 1.99 0 0 0 3 5v14a2 2 0 0 0 2 2h14c.55 0 1.052-.22 1.41-.59",key:"mmje98"}],["path",{d:"M21 15V5a2 2 0 0 0-2-2H9",key:"43el77"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const os=f("ImagePlusIcon",[["path",{d:"M16 5h6",key:"1vod17"}],["path",{d:"M19 2v6",key:"4bpg5p"}],["path",{d:"M21 11.5V19a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h7.5",key:"1ue2ih"}],["path",{d:"m21 15-3.086-3.086a2 2 0 0 0-2.828 0L6 21",key:"1xmnt7"}],["circle",{cx:"9",cy:"9",r:"2",key:"af1f0g"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const as=f("InboxIcon",[["polyline",{points:"22 12 16 12 14 15 10 15 8 12 2 12",key:"o97t9d"}],["path",{d:"M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z",key:"oot6mr"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ls=f("InfinityIcon",[["path",{d:"M12 12c-2-2.67-4-4-6-4a4 4 0 1 0 0 8c2 0 4-1.33 6-4Zm0 0c2 2.67 4 4 6 4a4 4 0 0 0 0-8c-2 0-4 1.33-6 4Z",key:"1z0uae"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const rs=f("InfoIcon",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["path",{d:"M12 16v-4",key:"1dtifu"}],["path",{d:"M12 8h.01",key:"e9boi3"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const is=f("KeyRoundIcon",[["path",{d:"M2.586 17.414A2 2 0 0 0 2 18.828V21a1 1 0 0 0 1 1h3a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h1a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h.172a2 2 0 0 0 1.414-.586l.814-.814a6.5 6.5 0 1 0-4-4z",key:"1s6t7t"}],["circle",{cx:"16.5",cy:"7.5",r:".5",fill:"currentColor",key:"w0ekpg"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ss=f("KeyIcon",[["path",{d:"m15.5 7.5 2.3 2.3a1 1 0 0 0 1.4 0l2.1-2.1a1 1 0 0 0 0-1.4L19 4",key:"g0fldk"}],["path",{d:"m21 2-9.6 9.6",key:"1j0ho8"}],["circle",{cx:"7.5",cy:"15.5",r:"5.5",key:"yqb3hr"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const cs=f("LaptopIcon",[["path",{d:"M20 16V7a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v9m16 0H4m16 0 1.28 2.55a1 1 0 0 1-.9 1.45H3.62a1 1 0 0 1-.9-1.45L4 16",key:"tarvll"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ds=f("LayersIcon",[["path",{d:"m12.83 2.18a2 2 0 0 0-1.66 0L2.6 6.08a1 1 0 0 0 0 1.83l8.58 3.91a2 2 0 0 0 1.66 0l8.58-3.9a1 1 0 0 0 0-1.83Z",key:"8b97xw"}],["path",{d:"m22 17.65-9.17 4.16a2 2 0 0 1-1.66 0L2 17.65",key:"dd6zsq"}],["path",{d:"m22 12.65-9.17 4.16a2 2 0 0 1-1.66 0L2 12.65",key:"ep9fru"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const us=f("LayoutDashboardIcon",[["rect",{width:"7",height:"9",x:"3",y:"3",rx:"1",key:"10lvy0"}],["rect",{width:"7",height:"5",x:"14",y:"3",rx:"1",key:"16une8"}],["rect",{width:"7",height:"9",x:"14",y:"12",rx:"1",key:"1hutg5"}],["rect",{width:"7",height:"5",x:"3",y:"16",rx:"1",key:"ldoo1y"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ps=f("LayoutTemplateIcon",[["rect",{width:"18",height:"7",x:"3",y:"3",rx:"1",key:"f1a2em"}],["rect",{width:"9",height:"7",x:"3",y:"14",rx:"1",key:"jqznyg"}],["rect",{width:"5",height:"7",x:"16",y:"14",rx:"1",key:"q5h2i8"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const fs=f("LightbulbIcon",[["path",{d:"M15 14c.2-1 .7-1.7 1.5-2.5 1-.9 1.5-2.2 1.5-3.5A6 6 0 0 0 6 8c0 1 .2 2.2 1.5 3.5.7.7 1.3 1.5 1.5 2.5",key:"1gvzjb"}],["path",{d:"M9 18h6",key:"x1upvd"}],["path",{d:"M10 22h4",key:"ceow96"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ys=f("Link2Icon",[["path",{d:"M9 17H7A5 5 0 0 1 7 7h2",key:"8i5ue5"}],["path",{d:"M15 7h2a5 5 0 1 1 0 10h-2",key:"1b9ql8"}],["line",{x1:"8",x2:"16",y1:"12",y2:"12",key:"1jonct"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const hs=f("ListChecksIcon",[["path",{d:"m3 17 2 2 4-4",key:"1jhpwq"}],["path",{d:"m3 7 2 2 4-4",key:"1obspn"}],["path",{d:"M13 6h8",key:"15sg57"}],["path",{d:"M13 12h8",key:"h98zly"}],["path",{d:"M13 18h8",key:"oe0vm4"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const vs=f("ListOrderedIcon",[["path",{d:"M10 12h11",key:"6m4ad9"}],["path",{d:"M10 18h11",key:"11hvi2"}],["path",{d:"M10 6h11",key:"c7qv1k"}],["path",{d:"M4 10h2",key:"16xx2s"}],["path",{d:"M4 6h1v4",key:"cnovpq"}],["path",{d:"M6 18H4c0-1 2-2 2-3s-1-1.5-2-1",key:"m9a95d"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ms=f("ListTreeIcon",[["path",{d:"M21 12h-8",key:"1bmf0i"}],["path",{d:"M21 6H8",key:"1pqkrb"}],["path",{d:"M21 18h-8",key:"1tm79t"}],["path",{d:"M3 6v4c0 1.1.9 2 2 2h3",key:"1ywdgy"}],["path",{d:"M3 10v6c0 1.1.9 2 2 2h3",key:"2wc746"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const gs=f("LoaderCircleIcon",[["path",{d:"M21 12a9 9 0 1 1-6.219-8.56",key:"13zald"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ks=f("LockKeyholeIcon",[["circle",{cx:"12",cy:"16",r:"1",key:"1au0dj"}],["rect",{x:"3",y:"10",width:"18",height:"12",rx:"2",key:"6s8ecr"}],["path",{d:"M7 10V7a5 5 0 0 1 10 0v3",key:"1pqi11"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ws=f("LockOpenIcon",[["rect",{width:"18",height:"11",x:"3",y:"11",rx:"2",ry:"2",key:"1w4ew1"}],["path",{d:"M7 11V7a5 5 0 0 1 9.9-1",key:"1mm8w8"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const xs=f("LockIcon",[["rect",{width:"18",height:"11",x:"3",y:"11",rx:"2",ry:"2",key:"1w4ew1"}],["path",{d:"M7 11V7a5 5 0 0 1 10 0v4",key:"fwvmzm"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const bs=f("LogOutIcon",[["path",{d:"M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4",key:"1uf3rs"}],["polyline",{points:"16 17 21 12 16 7",key:"1gabdz"}],["line",{x1:"21",x2:"9",y1:"12",y2:"12",key:"1uyos4"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ms=f("MenuIcon",[["line",{x1:"4",x2:"20",y1:"12",y2:"12",key:"1e0a9i"}],["line",{x1:"4",x2:"20",y1:"6",y2:"6",key:"1owob3"}],["line",{x1:"4",x2:"20",y1:"18",y2:"18",key:"yk5zj1"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Cs=f("MessageSquareCodeIcon",[["path",{d:"M10 7.5 8 10l2 2.5",key:"xb17xw"}],["path",{d:"m14 7.5 2 2.5-2 2.5",key:"5rap1v"}],["path",{d:"M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z",key:"1lielz"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Os=f("MessageSquareDashedIcon",[["path",{d:"M10 17H7l-4 4v-7",key:"1r71xu"}],["path",{d:"M14 17h1",key:"nufu4t"}],["path",{d:"M14 3h1",key:"1ec4yj"}],["path",{d:"M19 3a2 2 0 0 1 2 2",key:"18rm91"}],["path",{d:"M21 14v1a2 2 0 0 1-2 2",key:"29akq3"}],["path",{d:"M21 9v1",key:"mxsmne"}],["path",{d:"M3 9v1",key:"1r0deq"}],["path",{d:"M5 3a2 2 0 0 0-2 2",key:"y57alp"}],["path",{d:"M9 3h1",key:"1yesri"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Is=f("MessageSquarePlusIcon",[["path",{d:"M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z",key:"1lielz"}],["path",{d:"M12 7v6",key:"lw1j43"}],["path",{d:"M9 10h6",key:"9gxzsh"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const As=f("MessageSquareQuoteIcon",[["path",{d:"M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z",key:"1lielz"}],["path",{d:"M8 12a2 2 0 0 0 2-2V8H8",key:"1jfesj"}],["path",{d:"M14 12a2 2 0 0 0 2-2V8h-2",key:"1dq9mh"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ps=f("MessageSquareIcon",[["path",{d:"M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z",key:"1lielz"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Es=f("MessagesSquareIcon",[["path",{d:"M14 9a2 2 0 0 1-2 2H6l-4 4V4a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2z",key:"p1xzt8"}],["path",{d:"M18 9h2a2 2 0 0 1 2 2v11l-4-4h-6a2 2 0 0 1-2-2v-1",key:"1cx29u"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Bs=f("MicOffIcon",[["line",{x1:"2",x2:"22",y1:"2",y2:"22",key:"a6p6uj"}],["path",{d:"M18.89 13.23A7.12 7.12 0 0 0 19 12v-2",key:"80xlxr"}],["path",{d:"M5 10v2a7 7 0 0 0 12 5",key:"p2k8kg"}],["path",{d:"M15 9.34V5a3 3 0 0 0-5.68-1.33",key:"1gzdoj"}],["path",{d:"M9 9v3a3 3 0 0 0 5.12 2.12",key:"r2i35w"}],["line",{x1:"12",x2:"12",y1:"19",y2:"22",key:"x3vr5v"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ss=f("MicIcon",[["path",{d:"M12 2a3 3 0 0 0-3 3v7a3 3 0 0 0 6 0V5a3 3 0 0 0-3-3Z",key:"131961"}],["path",{d:"M19 10v2a7 7 0 0 1-14 0v-2",key:"1vc78b"}],["line",{x1:"12",x2:"12",y1:"19",y2:"22",key:"x3vr5v"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ds=f("MinusIcon",[["path",{d:"M5 12h14",key:"1ays0h"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const _s=f("MoonIcon",[["path",{d:"M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z",key:"a7tn18"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Rs=f("MoveVerticalIcon",[["path",{d:"M12 2v20",key:"t6zp3m"}],["path",{d:"m8 18 4 4 4-4",key:"bh5tu3"}],["path",{d:"m8 6 4-4 4 4",key:"ybng9g"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ls=f("PackagePlusIcon",[["path",{d:"M16 16h6",key:"100bgy"}],["path",{d:"M19 13v6",key:"85cyf1"}],["path",{d:"M21 10V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l2-1.14",key:"e7tb2h"}],["path",{d:"m7.5 4.27 9 5.15",key:"1c824w"}],["polyline",{points:"3.29 7 12 12 20.71 7",key:"ousv84"}],["line",{x1:"12",x2:"12",y1:"22",y2:"12",key:"a4e8g8"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ts=f("PanelLeftCloseIcon",[["rect",{width:"18",height:"18",x:"3",y:"3",rx:"2",key:"afitv7"}],["path",{d:"M9 3v18",key:"fh3hqa"}],["path",{d:"m16 15-3-3 3-3",key:"14y99z"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const zs=f("PanelLeftOpenIcon",[["rect",{width:"18",height:"18",x:"3",y:"3",rx:"2",key:"afitv7"}],["path",{d:"M9 3v18",key:"fh3hqa"}],["path",{d:"m14 9 3 3-3 3",key:"8010ee"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const qs=f("PanelLeftIcon",[["rect",{width:"18",height:"18",x:"3",y:"3",rx:"2",key:"afitv7"}],["path",{d:"M9 3v18",key:"fh3hqa"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const $s=f("PauseIcon",[["rect",{x:"14",y:"4",width:"4",height:"16",rx:"1",key:"zuxfzm"}],["rect",{x:"6",y:"4",width:"4",height:"16",rx:"1",key:"1okwgv"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Fs=f("PenLineIcon",[["path",{d:"M12 20h9",key:"t2du7b"}],["path",{d:"M16.376 3.622a1 1 0 0 1 3.002 3.002L7.368 18.635a2 2 0 0 1-.855.506l-2.872.838a.5.5 0 0 1-.62-.62l.838-2.872a2 2 0 0 1 .506-.854z",key:"1ykcvy"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Hs=f("PenIcon",[["path",{d:"M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z",key:"1a8usu"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Vs=f("PencilIcon",[["path",{d:"M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z",key:"1a8usu"}],["path",{d:"m15 5 4 4",key:"1mk7zo"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const js=f("PillIcon",[["path",{d:"m10.5 20.5 10-10a4.95 4.95 0 1 0-7-7l-10 10a4.95 4.95 0 1 0 7 7Z",key:"wa1lgi"}],["path",{d:"m8.5 8.5 7 7",key:"rvfmvr"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ns=f("PinOffIcon",[["path",{d:"M12 17v5",key:"bb1du9"}],["path",{d:"M15 9.34V7a1 1 0 0 1 1-1 2 2 0 0 0 0-4H7.89",key:"znwnzq"}],["path",{d:"m2 2 20 20",key:"1ooewy"}],["path",{d:"M9 9v1.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16a1 1 0 0 0 1 1h11",key:"c9qhm2"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ws=f("PinIcon",[["path",{d:"M12 17v5",key:"bb1du9"}],["path",{d:"M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V7a1 1 0 0 1 1-1 2 2 0 0 0 0-4H8a2 2 0 0 0 0 4 1 1 0 0 1 1 1z",key:"1nkz8b"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Us=f("PlayIcon",[["polygon",{points:"6 3 20 12 6 21 6 3",key:"1oa8hb"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ks=f("PlugZapIcon",[["path",{d:"M6.3 20.3a2.4 2.4 0 0 0 3.4 0L12 18l-6-6-2.3 2.3a2.4 2.4 0 0 0 0 3.4Z",key:"goz73y"}],["path",{d:"m2 22 3-3",key:"19mgm9"}],["path",{d:"M7.5 13.5 10 11",key:"7xgeeb"}],["path",{d:"M10.5 16.5 13 14",key:"10btkg"}],["path",{d:"m18 3-4 4h6l-4 4",key:"16psg9"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Xs=f("PlugIcon",[["path",{d:"M12 22v-5",key:"1ega77"}],["path",{d:"M9 8V2",key:"14iosj"}],["path",{d:"M15 8V2",key:"18g5xt"}],["path",{d:"M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z",key:"osxo6l"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Gs=f("PlusIcon",[["path",{d:"M5 12h14",key:"1ays0h"}],["path",{d:"M12 5v14",key:"s699le"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Zs=f("PowerIcon",[["path",{d:"M12 2v10",key:"mnfbl"}],["path",{d:"M18.4 6.6a9 9 0 1 1-12.77.04",key:"obofu9"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ys=f("QuoteIcon",[["path",{d:"M16 3a2 2 0 0 0-2 2v6a2 2 0 0 0 2 2 1 1 0 0 1 1 1v1a2 2 0 0 1-2 2 1 1 0 0 0-1 1v2a1 1 0 0 0 1 1 6 6 0 0 0 6-6V5a2 2 0 0 0-2-2z",key:"rib7q0"}],["path",{d:"M5 3a2 2 0 0 0-2 2v6a2 2 0 0 0 2 2 1 1 0 0 1 1 1v1a2 2 0 0 1-2 2 1 1 0 0 0-1 1v2a1 1 0 0 0 1 1 6 6 0 0 0 6-6V5a2 2 0 0 0-2-2z",key:"1ymkrd"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Qs=f("RadarIcon",[["path",{d:"M19.07 4.93A10 10 0 0 0 6.99 3.34",key:"z3du51"}],["path",{d:"M4 6h.01",key:"oypzma"}],["path",{d:"M2.29 9.62A10 10 0 1 0 21.31 8.35",key:"qzzz0"}],["path",{d:"M16.24 7.76A6 6 0 1 0 8.23 16.67",key:"1yjesh"}],["path",{d:"M12 18h.01",key:"mhygvu"}],["path",{d:"M17.99 11.66A6 6 0 0 1 15.77 16.67",key:"1u2y91"}],["circle",{cx:"12",cy:"12",r:"2",key:"1c9p78"}],["path",{d:"m13.41 10.59 5.66-5.66",key:"mhq4k0"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Js=f("RadioTowerIcon",[["path",{d:"M4.9 16.1C1 12.2 1 5.8 4.9 1.9",key:"s0qx1y"}],["path",{d:"M7.8 4.7a6.14 6.14 0 0 0-.8 7.5",key:"1idnkw"}],["circle",{cx:"12",cy:"9",r:"2",key:"1092wv"}],["path",{d:"M16.2 4.8c2 2 2.26 5.11.8 7.47",key:"ojru2q"}],["path",{d:"M19.1 1.9a9.96 9.96 0 0 1 0 14.1",key:"rhi7fg"}],["path",{d:"M9.5 18h5",key:"mfy3pd"}],["path",{d:"m8 22 4-11 4 11",key:"25yftu"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ec=f("RadioIcon",[["path",{d:"M4.9 19.1C1 15.2 1 8.8 4.9 4.9",key:"1vaf9d"}],["path",{d:"M7.8 16.2c-2.3-2.3-2.3-6.1 0-8.5",key:"u1ii0m"}],["circle",{cx:"12",cy:"12",r:"2",key:"1c9p78"}],["path",{d:"M16.2 7.8c2.3 2.3 2.3 6.1 0 8.5",key:"1j5fej"}],["path",{d:"M19.1 4.9C23 8.8 23 15.1 19.1 19",key:"10b0cb"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const tc=f("RefreshCwIcon",[["path",{d:"M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8",key:"v9h5vc"}],["path",{d:"M21 3v5h-5",key:"1q7to0"}],["path",{d:"M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16",key:"3uifl3"}],["path",{d:"M8 16H3v5",key:"1cv678"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const nc=f("RocketIcon",[["path",{d:"M4.5 16.5c-1.5 1.26-2 5-2 5s3.74-.5 5-2c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09z",key:"m3kijz"}],["path",{d:"m12 15-3-3a22 22 0 0 1 2-3.95A12.88 12.88 0 0 1 22 2c0 2.72-.78 7.5-6 11a22.35 22.35 0 0 1-4 2z",key:"1fmvmk"}],["path",{d:"M9 12H4s.55-3.03 2-4c1.62-1.08 5 0 5 0",key:"1f8sc4"}],["path",{d:"M12 15v5s3.03-.55 4-2c1.08-1.62 0-5 0-5",key:"qeys4"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const oc=f("RotateCcwIcon",[["path",{d:"M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8",key:"1357e3"}],["path",{d:"M3 3v5h5",key:"1xhq8a"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ac=f("RotateCwIcon",[["path",{d:"M21 12a9 9 0 1 1-9-9c2.52 0 4.93 1 6.74 2.74L21 8",key:"1p45f6"}],["path",{d:"M21 3v5h-5",key:"1q7to0"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const lc=f("SaveIcon",[["path",{d:"M15.2 3a2 2 0 0 1 1.4.6l3.8 3.8a2 2 0 0 1 .6 1.4V19a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z",key:"1c8476"}],["path",{d:"M17 21v-7a1 1 0 0 0-1-1H8a1 1 0 0 0-1 1v7",key:"1ydtos"}],["path",{d:"M7 3v4a1 1 0 0 0 1 1h7",key:"t51u73"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const rc=f("ScaleIcon",[["path",{d:"m16 16 3-8 3 8c-.87.65-1.92 1-3 1s-2.13-.35-3-1Z",key:"7g6ntu"}],["path",{d:"m2 16 3-8 3 8c-.87.65-1.92 1-3 1s-2.13-.35-3-1Z",key:"ijws7r"}],["path",{d:"M7 21h10",key:"1b0cd5"}],["path",{d:"M12 3v18",key:"108xh3"}],["path",{d:"M3 7h2c2 0 5-1 7-2 2 1 5 2 7 2h2",key:"3gwbw2"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const ic=f("ScanSearchIcon",[["path",{d:"M3 7V5a2 2 0 0 1 2-2h2",key:"aa7l1z"}],["path",{d:"M17 3h2a2 2 0 0 1 2 2v2",key:"4qcy5o"}],["path",{d:"M21 17v2a2 2 0 0 1-2 2h-2",key:"6vwrx8"}],["path",{d:"M7 21H5a2 2 0 0 1-2-2v-2",key:"ioqczr"}],["circle",{cx:"12",cy:"12",r:"3",key:"1v7zrd"}],["path",{d:"m16 16-1.9-1.9",key:"1dq9hf"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const sc=f("ScrollTextIcon",[["path",{d:"M15 12h-5",key:"r7krc0"}],["path",{d:"M15 8h-5",key:"1khuty"}],["path",{d:"M19 17V5a2 2 0 0 0-2-2H4",key:"zz82l3"}],["path",{d:"M8 21h12a2 2 0 0 0 2-2v-1a1 1 0 0 0-1-1H11a1 1 0 0 0-1 1v1a2 2 0 1 1-4 0V5a2 2 0 1 0-4 0v2a1 1 0 0 0 1 1h3",key:"1ph1d7"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const cc=f("SearchXIcon",[["path",{d:"m13.5 8.5-5 5",key:"1cs55j"}],["path",{d:"m8.5 8.5 5 5",key:"a8mexj"}],["circle",{cx:"11",cy:"11",r:"8",key:"4ej97u"}],["path",{d:"m21 21-4.3-4.3",key:"1qie3q"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const dc=f("SearchIcon",[["circle",{cx:"11",cy:"11",r:"8",key:"4ej97u"}],["path",{d:"m21 21-4.3-4.3",key:"1qie3q"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const uc=f("SendIcon",[["path",{d:"M14.536 21.686a.5.5 0 0 0 .937-.024l6.5-19a.496.496 0 0 0-.635-.635l-19 6.5a.5.5 0 0 0-.024.937l7.93 3.18a2 2 0 0 1 1.112 1.11z",key:"1ffxy3"}],["path",{d:"m21.854 2.147-10.94 10.939",key:"12cjpa"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const pc=f("ServerIcon",[["rect",{width:"20",height:"8",x:"2",y:"2",rx:"2",ry:"2",key:"ngkwjq"}],["rect",{width:"20",height:"8",x:"2",y:"14",rx:"2",ry:"2",key:"iecqi9"}],["line",{x1:"6",x2:"6.01",y1:"6",y2:"6",key:"16zg32"}],["line",{x1:"6",x2:"6.01",y1:"18",y2:"18",key:"nzw8ys"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const fc=f("Settings2Icon",[["path",{d:"M20 7h-9",key:"3s1dr2"}],["path",{d:"M14 17H5",key:"gfn3mx"}],["circle",{cx:"17",cy:"17",r:"3",key:"18b49y"}],["circle",{cx:"7",cy:"7",r:"3",key:"dfmy0x"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const yc=f("SettingsIcon",[["path",{d:"M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2z",key:"1qme2f"}],["circle",{cx:"12",cy:"12",r:"3",key:"1v7zrd"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const hc=f("ShieldAlertIcon",[["path",{d:"M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z",key:"oel41y"}],["path",{d:"M12 8v4",key:"1got3b"}],["path",{d:"M12 16h.01",key:"1drbdi"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const vc=f("ShieldCheckIcon",[["path",{d:"M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z",key:"oel41y"}],["path",{d:"m9 12 2 2 4-4",key:"dzmm74"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const mc=f("ShieldQuestionIcon",[["path",{d:"M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z",key:"oel41y"}],["path",{d:"M9.1 9a3 3 0 0 1 5.82 1c0 2-3 3-3 3",key:"mhlwft"}],["path",{d:"M12 17h.01",key:"p32p05"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const gc=f("ShieldIcon",[["path",{d:"M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z",key:"oel41y"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const kc=f("ShuffleIcon",[["path",{d:"M2 18h1.4c1.3 0 2.5-.6 3.3-1.7l6.1-8.6c.7-1.1 2-1.7 3.3-1.7H22",key:"1wmou1"}],["path",{d:"m18 2 4 4-4 4",key:"pucp1d"}],["path",{d:"M2 6h1.9c1.5 0 2.9.9 3.6 2.2",key:"10bdb2"}],["path",{d:"M22 18h-5.9c-1.3 0-2.6-.7-3.3-1.8l-.5-.8",key:"vgxac0"}],["path",{d:"m18 14 4 4-4 4",key:"10pe0f"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const wc=f("SlidersHorizontalIcon",[["line",{x1:"21",x2:"14",y1:"4",y2:"4",key:"obuewd"}],["line",{x1:"10",x2:"3",y1:"4",y2:"4",key:"1q6298"}],["line",{x1:"21",x2:"12",y1:"12",y2:"12",key:"1iu8h1"}],["line",{x1:"8",x2:"3",y1:"12",y2:"12",key:"ntss68"}],["line",{x1:"21",x2:"16",y1:"20",y2:"20",key:"14d8ph"}],["line",{x1:"12",x2:"3",y1:"20",y2:"20",key:"m0wm8r"}],["line",{x1:"14",x2:"14",y1:"2",y2:"6",key:"14e1ph"}],["line",{x1:"8",x2:"8",y1:"10",y2:"14",key:"1i6ji0"}],["line",{x1:"16",x2:"16",y1:"18",y2:"22",key:"1lctlv"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const xc=f("SmartphoneIcon",[["rect",{width:"14",height:"20",x:"5",y:"2",rx:"2",ry:"2",key:"1yt0o3"}],["path",{d:"M12 18h.01",key:"mhygvu"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const bc=f("SparklesIcon",[["path",{d:"M9.937 15.5A2 2 0 0 0 8.5 14.063l-6.135-1.582a.5.5 0 0 1 0-.962L8.5 9.936A2 2 0 0 0 9.937 8.5l1.582-6.135a.5.5 0 0 1 .963 0L14.063 8.5A2 2 0 0 0 15.5 9.937l6.135 1.581a.5.5 0 0 1 0 .964L15.5 14.063a2 2 0 0 0-1.437 1.437l-1.582 6.135a.5.5 0 0 1-.963 0z",key:"4pj2yx"}],["path",{d:"M20 3v4",key:"1olli1"}],["path",{d:"M22 5h-4",key:"1gvqau"}],["path",{d:"M4 17v2",key:"vumght"}],["path",{d:"M5 18H3",key:"zchphs"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Mc=f("SplitIcon",[["path",{d:"M16 3h5v5",key:"1806ms"}],["path",{d:"M8 3H3v5",key:"15dfkv"}],["path",{d:"M12 22v-8.3a4 4 0 0 0-1.172-2.872L3 3",key:"1qrqzj"}],["path",{d:"m15 9 6-6",key:"ko1vev"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Cc=f("SquareCheckBigIcon",[["path",{d:"M21 10.5V19a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h12.5",key:"1uzm8b"}],["path",{d:"m9 11 3 3L22 4",key:"1pflzl"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Oc=f("SquareTerminalIcon",[["path",{d:"m7 11 2-2-2-2",key:"1lz0vl"}],["path",{d:"M11 13h4",key:"1p7l4v"}],["rect",{width:"18",height:"18",x:"3",y:"3",rx:"2",ry:"2",key:"1m3agn"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ic=f("SquareIcon",[["rect",{width:"18",height:"18",x:"3",y:"3",rx:"2",key:"afitv7"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ac=f("StarIcon",[["path",{d:"M11.525 2.295a.53.53 0 0 1 .95 0l2.31 4.679a2.123 2.123 0 0 0 1.595 1.16l5.166.756a.53.53 0 0 1 .294.904l-3.736 3.638a2.123 2.123 0 0 0-.611 1.878l.882 5.14a.53.53 0 0 1-.771.56l-4.618-2.428a2.122 2.122 0 0 0-1.973 0L6.396 21.01a.53.53 0 0 1-.77-.56l.881-5.139a2.122 2.122 0 0 0-.611-1.879L2.16 9.795a.53.53 0 0 1 .294-.906l5.165-.755a2.122 2.122 0 0 0 1.597-1.16z",key:"r04s7s"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Pc=f("StethoscopeIcon",[["path",{d:"M11 2v2",key:"1539x4"}],["path",{d:"M5 2v2",key:"1yf1q8"}],["path",{d:"M5 3H4a2 2 0 0 0-2 2v4a6 6 0 0 0 12 0V5a2 2 0 0 0-2-2h-1",key:"rb5t3r"}],["path",{d:"M8 15a6 6 0 0 0 12 0v-3",key:"x18d4x"}],["circle",{cx:"20",cy:"10",r:"2",key:"ts1r5v"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Ec=f("SunMoonIcon",[["path",{d:"M12 8a2.83 2.83 0 0 0 4 4 4 4 0 1 1-4-4",key:"1fu5g2"}],["path",{d:"M12 2v2",key:"tus03m"}],["path",{d:"M12 20v2",key:"1lh1kg"}],["path",{d:"m4.9 4.9 1.4 1.4",key:"b9915j"}],["path",{d:"m17.7 17.7 1.4 1.4",key:"qc3ed3"}],["path",{d:"M2 12h2",key:"1t8f8n"}],["path",{d:"M20 12h2",key:"1q8mjw"}],["path",{d:"m6.3 17.7-1.4 1.4",key:"5gca6"}],["path",{d:"m19.1 4.9-1.4 1.4",key:"wpu9u6"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Bc=f("SunIcon",[["circle",{cx:"12",cy:"12",r:"4",key:"4exip2"}],["path",{d:"M12 2v2",key:"tus03m"}],["path",{d:"M12 20v2",key:"1lh1kg"}],["path",{d:"m4.93 4.93 1.41 1.41",key:"149t6j"}],["path",{d:"m17.66 17.66 1.41 1.41",key:"ptbguv"}],["path",{d:"M2 12h2",key:"1t8f8n"}],["path",{d:"M20 12h2",key:"1q8mjw"}],["path",{d:"m6.34 17.66-1.41 1.41",key:"1m8zz5"}],["path",{d:"m19.07 4.93-1.41 1.41",key:"1shlcs"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Sc=f("TagIcon",[["path",{d:"M12.586 2.586A2 2 0 0 0 11.172 2H4a2 2 0 0 0-2 2v7.172a2 2 0 0 0 .586 1.414l8.704 8.704a2.426 2.426 0 0 0 3.42 0l6.58-6.58a2.426 2.426 0 0 0 0-3.42z",key:"vktsd0"}],["circle",{cx:"7.5",cy:"7.5",r:".5",fill:"currentColor",key:"kqv944"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Dc=f("TerminalIcon",[["polyline",{points:"4 17 10 11 4 5",key:"akl6gq"}],["line",{x1:"12",x2:"20",y1:"19",y2:"19",key:"q2wloq"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const _c=f("TimerIcon",[["line",{x1:"10",x2:"14",y1:"2",y2:"2",key:"14vaq8"}],["line",{x1:"12",x2:"15",y1:"14",y2:"11",key:"17fdiu"}],["circle",{cx:"12",cy:"14",r:"8",key:"1e1u0o"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Rc=f("ToggleLeftIcon",[["rect",{width:"20",height:"12",x:"2",y:"6",rx:"6",ry:"6",key:"f2vt7d"}],["circle",{cx:"8",cy:"12",r:"2",key:"1nvbw3"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Lc=f("ToggleRightIcon",[["rect",{width:"20",height:"12",x:"2",y:"6",rx:"6",ry:"6",key:"f2vt7d"}],["circle",{cx:"16",cy:"12",r:"2",key:"4ma0v8"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Tc=f("Trash2Icon",[["path",{d:"M3 6h18",key:"d0wm0j"}],["path",{d:"M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6",key:"4alrt4"}],["path",{d:"M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2",key:"v07s0e"}],["line",{x1:"10",x2:"10",y1:"11",y2:"17",key:"1uufr5"}],["line",{x1:"14",x2:"14",y1:"11",y2:"17",key:"xtxkd"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const zc=f("TrendingUpIcon",[["polyline",{points:"22 7 13.5 15.5 8.5 10.5 2 17",key:"126l90"}],["polyline",{points:"16 7 22 7 22 13",key:"kwv8wd"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const qc=f("TriangleAlertIcon",[["path",{d:"m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3",key:"wmoenq"}],["path",{d:"M12 9v4",key:"juzpu7"}],["path",{d:"M12 17h.01",key:"p32p05"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const $c=f("Undo2Icon",[["path",{d:"M9 14 4 9l5-5",key:"102s5s"}],["path",{d:"M4 9h10.5a5.5 5.5 0 0 1 5.5 5.5a5.5 5.5 0 0 1-5.5 5.5H11",key:"f3b9sd"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Fc=f("UnlinkIcon",[["path",{d:"m18.84 12.25 1.72-1.71h-.02a5.004 5.004 0 0 0-.12-7.07 5.006 5.006 0 0 0-6.95 0l-1.72 1.71",key:"yqzxt4"}],["path",{d:"m5.17 11.75-1.71 1.71a5.004 5.004 0 0 0 .12 7.07 5.006 5.006 0 0 0 6.95 0l1.71-1.71",key:"4qinb0"}],["line",{x1:"8",x2:"8",y1:"2",y2:"5",key:"1041cp"}],["line",{x1:"2",x2:"5",y1:"8",y2:"8",key:"14m1p5"}],["line",{x1:"16",x2:"16",y1:"19",y2:"22",key:"rzdirn"}],["line",{x1:"19",x2:"22",y1:"16",y2:"16",key:"ox905f"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Hc=f("UserMinusIcon",[["path",{d:"M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2",key:"1yyitq"}],["circle",{cx:"9",cy:"7",r:"4",key:"nufk8"}],["line",{x1:"22",x2:"16",y1:"11",y2:"11",key:"1shjgl"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Vc=f("UserIcon",[["path",{d:"M19 21v-2a4 4 0 0 0-4-4H9a4 4 0 0 0-4 4v2",key:"975kel"}],["circle",{cx:"12",cy:"7",r:"4",key:"17ys0d"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const jc=f("UsersIcon",[["path",{d:"M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2",key:"1yyitq"}],["circle",{cx:"9",cy:"7",r:"4",key:"nufk8"}],["path",{d:"M22 21v-2a4 4 0 0 0-3-3.87",key:"kshegd"}],["path",{d:"M16 3.13a4 4 0 0 1 0 7.75",key:"1da9ce"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Nc=f("Volume2Icon",[["path",{d:"M11 4.702a.705.705 0 0 0-1.203-.498L6.413 7.587A1.4 1.4 0 0 1 5.416 8H3a1 1 0 0 0-1 1v6a1 1 0 0 0 1 1h2.416a1.4 1.4 0 0 1 .997.413l3.383 3.384A.705.705 0 0 0 11 19.298z",key:"uqj9uw"}],["path",{d:"M16 9a5 5 0 0 1 0 6",key:"1q6k2b"}],["path",{d:"M19.364 18.364a9 9 0 0 0 0-12.728",key:"ijwkga"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Wc=f("VolumeXIcon",[["path",{d:"M11 4.702a.705.705 0 0 0-1.203-.498L6.413 7.587A1.4 1.4 0 0 1 5.416 8H3a1 1 0 0 0-1 1v6a1 1 0 0 0 1 1h2.416a1.4 1.4 0 0 1 .997.413l3.383 3.384A.705.705 0 0 0 11 19.298z",key:"uqj9uw"}],["line",{x1:"22",x2:"16",y1:"9",y2:"15",key:"1ewh16"}],["line",{x1:"16",x2:"22",y1:"9",y2:"15",key:"5ykzw1"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Uc=f("WifiOffIcon",[["path",{d:"M12 20h.01",key:"zekei9"}],["path",{d:"M8.5 16.429a5 5 0 0 1 7 0",key:"1bycff"}],["path",{d:"M5 12.859a10 10 0 0 1 5.17-2.69",key:"1dl1wf"}],["path",{d:"M19 12.859a10 10 0 0 0-2.007-1.523",key:"4k23kn"}],["path",{d:"M2 8.82a15 15 0 0 1 4.177-2.643",key:"1grhjp"}],["path",{d:"M22 8.82a15 15 0 0 0-11.288-3.764",key:"z3jwby"}],["path",{d:"m2 2 20 20",key:"1ooewy"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Kc=f("WorkflowIcon",[["rect",{width:"8",height:"8",x:"3",y:"3",rx:"2",key:"by2w9f"}],["path",{d:"M7 11v4a2 2 0 0 0 2 2h4",key:"xkn7yn"}],["rect",{width:"8",height:"8",x:"13",y:"13",rx:"2",key:"1cgmvn"}]]);/**
 * @license lucide-vue-next v0.461.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const Xc=f("XIcon",[["path",{d:"M18 6 6 18",key:"1bl5f8"}],["path",{d:"m6 6 12 12",key:"d8bk6v"}]]);export{nr as $,Tr as A,ar as B,ii as C,Ws as D,Ri as E,ji as F,Zi as G,Wi as H,er as I,bc as J,is as K,gs as L,Ms as M,Jr as N,H as O,tr as P,Nr as Q,tc as R,ke as S,qc as T,Vc as U,Hs as V,Kc as W,or as X,lr as Y,pc as Z,Ci as _,Xc as a,Vs as a$,Is as a0,Ts as a1,hs as a2,dc as a3,zr as a4,Er as a5,Ns as a6,$r as a7,Fr as a8,Dr as a9,ni as aA,Ai as aB,fi as aC,Ur as aD,hi as aE,ps as aF,fs as aG,$c as aH,es as aI,Yr as aJ,oi as aK,Ui as aL,Ki as aM,As as aN,Sc as aO,Ti as aP,Cc as aQ,Ic as aR,wc as aS,Ii as aT,Gs as aU,si as aV,di as aW,Or as aX,Ir as aY,xs as aZ,ws as a_,Sr as aa,Qi as ab,ec as ac,ic as ad,Wr as ae,jr as af,Nc as ag,Wc as ah,Vr as ai,Bc as aj,_s as ak,wi as al,_i as am,xr as an,br as ao,Mr as ap,Cr as aq,Kr as ar,Fi as as,Fs as at,lc as au,Di as av,sc as aw,Us as ax,Ys as ay,ds as az,zs as b,gc as b$,mc as b0,nc as b1,Ji as b2,ei as b3,os as b4,Ss as b5,Bs as b6,Rs as b7,ns as b8,xi as b9,Js as bA,Si as bB,ac as bC,gi as bD,Rr as bE,$s as bF,ls as bG,Yi as bH,ri as bI,yi as bJ,ks as bK,Xs as bL,Zs as bM,qs as bN,Os as bO,Mc as bP,ui as bQ,Gr as bR,Lc as bS,Rc as bT,ss as bU,Ar as bV,Ac as bW,Bi as bX,kc as bY,_r as bZ,ys as b_,bi as ba,uc as bb,qi as bc,Pi as bd,zc as be,pi as bf,us as bg,Cs as bh,js as bi,Uc as bj,ts as bk,sr as bl,cr as bm,ur as bn,dr as bo,pr as bp,fr as bq,Oc as br,Xr as bs,Mi as bt,Pr as bu,Qs as bv,Ei as bw,xc as bx,cs as by,rs as bz,as as c,bs as c0,Vi as c1,Hr as c2,zi as c3,Ni as c4,Pc as c5,Gi as c6,Ps as c7,rc as c8,Ds as c9,Ks as ca,Dc as cb,ms as cc,ki as cd,vs as ce,vi as cf,Fc as cg,Lr as ch,fc as ci,qr as cj,Br as ck,Hi as cl,$i as cm,mi as cn,Hc as co,cc as cp,Oi as cq,Zr as cr,ci as cs,Ls as ct,Xi as cu,yc as d,vc as e,hc as f,_c as g,Li as h,Tc as i,li as j,oc as k,jc as l,Es as m,Jl as n,ti as o,Ec as p,hr as q,vr as r,mr as s,Bn as t,yr as u,gr as v,wr as w,kr as x,ai as y,Qr as z};
