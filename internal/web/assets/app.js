/* Every delete/detach form asks first, unless it brought its own confirm. */
document.addEventListener('submit',e=>{
  const f=e.target;if(!(f instanceof HTMLFormElement)||f.hasAttribute('onsubmit'))return;
  const a=f.querySelector('input[name=_action]');if(!a||a.value!=='delete')return;
  /* path relative to the mount point, so a reverse-proxy prefix does not matter */
  const p=new URL(f.action,location.href).pathname.replace(/^.*?(?=\/(lines|options|steps|documents|images)\/)/,'');
  const m=p.startsWith('/lines/')?'Remove this line from the assembly?':
    p.startsWith('/options/')?'Delete this option?':
    p.startsWith('/steps/')?'Delete this step, with its images and attached file?':
    p.startsWith('/documents/')?'Detach this file from the step?':
    p.startsWith('/images/')?'Remove this image?':'Delete this?';
  if(!confirm(m))e.preventDefault();
},true);

/* Naming review: the proposed name shows as a word diff; a click swaps in the
   real input (it is in the form all along, so a no-JS submit still works). */
document.querySelectorAll('.nprop .npn').forEach(s=>s.addEventListener('click',()=>{
  const i=s.parentElement.querySelector('.npi');s.hidden=true;i.hidden=false;i.focus();
  i.addEventListener('input',()=>{const a=s.closest('.nrow').querySelector('input[value=accept]');if(a)a.checked=true});
}));

const fit=d=>{const i=d.querySelector('img');if(!i.naturalWidth)return;
  const w=i.naturalWidth,h=i.naturalHeight,cw=d.parentElement.clientWidth||w,maxH=352;
  const k=Math.min(1,cw/h,maxH/w);   /* turned: visual size is h x w */
  d.style.width=h*k+'px';d.style.height=w*k+'px';i.style.width=w*k+'px';i.style.height=h*k+'px'};
/* 3D models zoom on Ctrl+scroll (or trackpad pinch, which arrives as Ctrl+wheel);
   a plain scroll goes to the page, so landing on a model doesn't stop scrolling.
   Capture phase on the host: it runs before model-viewer's own wheel handling. */
document.querySelectorAll('model-viewer').forEach(m=>m.addEventListener('wheel',e=>{
  if(e.ctrlKey){e.preventDefault();return}   /* also stops the browser's page zoom */
  e.stopImmediatePropagation();
},{capture:true,passive:false}));
document.querySelectorAll('.rot').forEach(d=>{const i=d.querySelector('img');
  i.complete?fit(d):i.addEventListener('load',()=>fit(d))});

/* 3D models zoom on Ctrl+scroll (a trackpad pinch arrives as Ctrl+wheel); a plain
   scroll goes to the page, so landing on a model no longer stops scrolling. The
   capture-phase listener runs before the viewer's own wheel handling. */
document.querySelectorAll('model-viewer').forEach(m=>m.addEventListener('wheel',e=>{
  if(e.ctrlKey){e.preventDefault();return}   /* also stops the browser page zoom */
  e.stopImmediatePropagation();
},{capture:true,passive:false}));
