const fragment=window.location.hash.slice(1)
if(fragment){
  sessionStorage.setItem('sd.access',fragment)
  history.replaceState(null,'','/')
}
const secret=sessionStorage.getItem('sd.access')||''
const headers=view=>({'X-SendDock':secret,'X-View':view||''})
export async function api(path,view,body,signal){
  const h=headers(view)
  const opt={headers:h,signal,keepalive:path==='lock'}
  if(body!==undefined){
    opt.method='POST'
    h['Content-Type']='application/json'
    opt.body=JSON.stringify(body)
  }
  let r
  try{r=await fetch('/api/'+path,opt)}
  catch(e){
    if(e.name==='AbortError')throw new Error('已中止操作')
    const failure=new Error('本机客户端未连接，请重新打开 SendDock')
    failure.disconnected=true
    throw failure
  }
  const response=await r.json().catch(()=>({error:'本机客户端响应异常'}))
  if(!r.ok){const err=new Error(response.error||('操作失败，状态码 '+r.status));err.status=r.status;throw err}
  return response
}
export function send(file,targets,view,onProgress,signal){
  return new Promise((resolve,reject)=>{
    const q=new URLSearchParams()
    targets.forEach(t=>q.append('to',t))
    if(file.pick)q.set('pick',file.pick)
    else if(file.sample)q.set('sample','1')
    else q.set('name',file.name)
    const xhr=new XMLHttpRequest()
    xhr.open('POST','/api/send?'+q)
    for(const [k,v] of Object.entries(headers(view)))xhr.setRequestHeader(k,v)
    xhr.responseType='json'
    xhr.upload.onprogress=e=>{if(e.lengthComputable)onProgress(Math.min(99,Math.floor(e.loaded*100/e.total)))}
    xhr.onerror=()=>reject(new Error('无法读取文件，请重新选择或检查本机服务'))
    xhr.onabort=()=>reject(new Error('已停止加入本机队列'))
    xhr.onload=()=>xhr.status===200?resolve(xhr.response):reject(new Error(xhr.response?.error||'加入队列失败'))
    const stop=()=>xhr.abort()
    signal.addEventListener('abort',stop,{once:true})
    xhr.onloadend=()=>signal.removeEventListener('abort',stop)
    xhr.send(file.source||null)
  })
}
export async function stream(view,signal,refresh,locked){
  while(!signal.aborted){
    try{
      const r=await fetch('/api/events',{headers:headers(view),signal})
      if(r.status===423||r.status===401){if(!signal.aborted)locked();return}
      if(!r.ok)throw new Error('连接中断')
      const reader=r.body.getReader()
      for(;;){
        const {done}=await reader.read()
        if(done)break
        refresh()
      }
    }catch{if(signal.aborted)return}
    refresh()
    await new Promise(resolve=>setTimeout(resolve,3500))
  }
}
