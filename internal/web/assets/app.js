/* Every delete/detach form asks first, unless it brought its own confirm. */
document.addEventListener('submit',e=>{
  const f=e.target;if(!(f instanceof HTMLFormElement)||f.hasAttribute('onsubmit'))return;
  const a=f.querySelector('input[name=_action]');if(!a||a.value!=='delete')return;
  const p=new URL(f.action,location.href).pathname;
  const m=p.startsWith('/lines/')?'Remove this line from the assembly?':
    p.startsWith('/options/')?'Delete this option?':
    p.startsWith('/steps/')?'Delete this step, with its images and attached file?':
    p.startsWith('/documents/')?'Detach this file from the step?':
    p.startsWith('/images/')?'Remove this image?':'Delete this?';
  if(!confirm(m))e.preventDefault();
},true);

const fit=d=>{const i=d.querySelector('img');if(!i.naturalWidth)return;
  const w=i.naturalWidth,h=i.naturalHeight,cw=d.parentElement.clientWidth||w,maxH=352;
  const k=Math.min(1,cw/h,maxH/w);   /* turned: visual size is h x w */
  d.style.width=h*k+'px';d.style.height=w*k+'px';i.style.width=w*k+'px';i.style.height=h*k+'px'};
document.querySelectorAll('.rot').forEach(d=>{const i=d.querySelector('img');
  i.complete?fit(d):i.addEventListener('load',()=>fit(d))});
