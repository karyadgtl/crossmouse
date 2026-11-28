(function(){
const cookieName='crossmouse_ui';
const errorBox=document.getElementById('error');
const edges=['left','right','top','bottom'];
let active='status';
let topologyLayout={version:1,monitors:[],neighbors:{}};

function token(){
const part=document.cookie.split('; ').find(function(item){return item.startsWith(cookieName+'=')});
return part?decodeURIComponent(part.slice(cookieName.length+1)):'';
}

function showError(err){
errorBox.textContent=err&&err.message?err.message:String(err||'');
errorBox.hidden=false;
}

function clearError(){
errorBox.hidden=true;
errorBox.textContent='';
}

async function api(path,options){
const headers=Object.assign({'X-CrossMouse-Token':token()},(options&&options.headers)||{});
if(!headers['X-CrossMouse-Token'])throw new Error('Session token missing; reload the dashboard root page');
const response=await fetch(path,Object.assign({},options,{headers:headers}));
const data=await response.json().catch(function(){return {}});
if(!response.ok)throw new Error(data.error||(response.status+' '+response.statusText));
return data;
}

function text(id,value){
document.getElementById(id).textContent=value===undefined||value===null||value===''?'—':String(value);
}

function setView(next){
active=next;
document.querySelectorAll('#tabs button').forEach(function(button){button.classList.toggle('active',button.dataset.tab===next)});
document.querySelectorAll('.view').forEach(function(view){view.classList.toggle('active',view.id===next)});
clearError();
if(next==='config'){
if(!document.getElementById('config-text').value)refreshConfig().catch(showError);
refreshSecret().catch(showError);
}
if(next==='topology'&&!document.getElementById('topology-monitors').children.length)refreshTopology().catch(showError);
if(next==='events')refreshLog().catch(showError);
if(next==='peers')refreshPeers().catch(showError);
if(next==='status')refreshStatus().catch(showError);
}

async function refreshStatus(){
const status=await api('/api/status');
text('device-id',status.device_id);
text('platform',status.platform);
text('layout-version',status.layout_version);
text('active-controller',status.active_controller);
text('link-state',status.link_state);
text('handoff-mode',status.handoff_mode);
text('handoff-target',status.handoff_target);
text('handoff-path',(status.handoff_path||[]).join(' → '));
text('connected-peers',status.connected_peers);
const connected=!!status.connected;
text('connection-state',connected?'connected':'disconnected');
text('current-role',status.role);
text('debug-state',status.debug?'on':'off');
const roleSelect=document.getElementById('role-select');
if(connected&&status.role)roleSelect.value=status.role;
roleSelect.disabled=connected;
const button=document.getElementById('connect-button');
button.dataset.connected=connected?'1':'0';
button.textContent=connected?'Disconnect':'Connect';
button.classList.toggle('danger',connected);
button.classList.toggle('primary',!connected);
const monitors=document.getElementById('monitors');
monitors.replaceChildren();
if(!status.monitors||!status.monitors.length){
const item=document.createElement('li');item.textContent='None configured';monitors.appendChild(item);
}
status.monitors.forEach(function(monitor){
const item=document.createElement('li');
item.textContent=monitor.id+' @ '+monitor.x+','+monitor.y+' '+monitor.width+'×'+monitor.height+' (scale '+monitor.scale+', rotation '+monitor.rotation+')';
monitors.appendChild(item);
});
const peers=await api('/api/peers');
const select=document.getElementById('handoff-target-select');
const previous=select.value;
select.replaceChildren();
const usable=(peers.peers||[]).filter(function(peer){return peer.connected&&peer.device_id!==status.device_id});
if(!usable.length){
const option=document.createElement('option');option.value='';option.textContent='No connected peers';select.appendChild(option);
}else{
usable.forEach(function(peer){
const option=document.createElement('option');option.value=peer.device_id;option.textContent=peer.device_id;select.appendChild(option);
});
if(usable.some(function(peer){return peer.device_id===previous}))select.value=previous;
}
}

async function refreshPeers(){
const data=await api('/api/peers');
const body=document.getElementById('peers-body');
body.replaceChildren();
const peers=data.peers||[];
if(!peers.length){
const row=document.createElement('tr');const cell=document.createElement('td');
cell.colSpan=5;cell.textContent='No peers discovered';row.appendChild(cell);body.appendChild(row);
return;
}
peers.forEach(function(peer){
const row=document.createElement('tr');
[peer.device_id,peer.address||'—',(peer.connected?'connected'+(peer.outbound?' · outbound':''):(peer.discovered?'discovered':'known'))+'',String(peer.layout_version||'—'),peer.last_seen||'—'].forEach(function(value){
const cell=document.createElement('td');cell.textContent=value;row.appendChild(cell);
});
body.appendChild(row);
});
}

async function refreshConfig(){
const config=await api('/api/config');
const area=document.getElementById('config-text');
if(!area.dataset.dirty)area.value=JSON.stringify(config,null,2);
document.getElementById('debug-toggle').checked=!!config.debug;
}

async function refreshSecret(){
const data=await api('/api/secret');
const field=document.getElementById('secret-field');
field.value=data.secret||'';
field.type='password';
document.getElementById('secret-view').textContent='View';
document.getElementById('secret-message').textContent='';
}

async function refreshLog(){
const data=await api('/api/log?limit=200');
document.getElementById('log-lines').textContent=(data.lines||[]).join('\n')||'No events yet';
}

async function refreshTopology(){
const layout=await api('/api/topology');
renderTopology(layout);
}

function renderTopology(layout){
topologyLayout=layout;
document.getElementById('topology-version').value=layout.version||1;
const root=document.getElementById('topology-monitors');
root.replaceChildren();
const monitors=layout.monitors||[];
if(!monitors.length){
const empty=document.createElement('p');empty.className='hint';empty.textContent='No monitors configured';root.appendChild(empty);
return;
}
monitors.forEach(function(monitor,index){
const wrap=document.createElement('div');
wrap.className='topology-monitor';
const heading=document.createElement('h3');heading.textContent='Monitor '+(index+1);wrap.appendChild(heading);
const grid=document.createElement('div');grid.className='topology-grid';
[['id','text'],['x','number'],['y','number'],['width','number'],['height','number'],['scale','number'],['rotation','number']].forEach(function(pair){
const label=document.createElement('label');
const span=document.createElement('span');span.textContent=pair[0];
const input=document.createElement('input');
input.type=pair[1];
if(pair[1]==='number')input.step=pair[0]==='scale'?'0.01':'1';
input.dataset.monitorIndex=String(index);
input.dataset.field=pair[0];
input.value=monitor[pair[0]]===undefined||monitor[pair[0]]===null?'':String(monitor[pair[0]]);
label.appendChild(span);label.appendChild(input);grid.appendChild(label);
});
wrap.appendChild(grid);
const edgesWrap=document.createElement('div');edgesWrap.className='topology-edges';
const byEdge=(layout.neighbors||{})[monitor.id]||{};
edges.forEach(function(edge){
const row=document.createElement('div');row.className='topology-edge';
const label=document.createElement('span');label.className='edge-label';label.textContent=edge;row.appendChild(label);
const neighbor=byEdge[edge]||{};
['device_id','monitor_id'].forEach(function(field){
const input=document.createElement('input');
input.type='text';
input.placeholder=field;
input.dataset.neighborMonitor=monitor.id;
input.dataset.neighborEdge=edge;
input.dataset.neighborField=field;
input.value=neighbor[field]||'';
row.appendChild(input);
});
edgesWrap.appendChild(row);
});
wrap.appendChild(edgesWrap);
const remove=document.createElement('button');
remove.type='button';remove.textContent='Remove monitor';remove.dataset.removeMonitor=String(index);
wrap.appendChild(remove);
root.appendChild(wrap);
});
}

function collectTopology(){
const version=parseInt(document.getElementById('topology-version').value,10)||1;
const monitors=[];
document.querySelectorAll('[data-monitor-index]').forEach(function(input){
const index=Number(input.dataset.monitorIndex);
while(monitors.length<=index)monitors.push({});
monitors[index][input.dataset.field]=input.type==='number'?Number(input.value):input.value;
});
const neighbors={};
document.querySelectorAll('[data-neighbor-monitor]').forEach(function(input){
const monitorID=input.dataset.neighborMonitor;
const edge=input.dataset.neighborEdge;
const value=input.value.trim();
if(!value)return;
if(!neighbors[monitorID])neighbors[monitorID]={};
if(!neighbors[monitorID][edge])neighbors[monitorID][edge]={device_id:'',monitor_id:''};
neighbors[monitorID][edge][input.dataset.neighborField]=value;
});
Object.keys(neighbors).forEach(function(monitorID){
Object.keys(neighbors[monitorID]).forEach(function(edge){
const neighbor=neighbors[monitorID][edge];
if(!neighbor.device_id||!neighbor.monitor_id)delete neighbors[monitorID][edge];
});
});
return {version:version,monitors:monitors,neighbors:neighbors};
}

async function saveConfig(){
const message=document.getElementById('config-message');
message.textContent='Saving…';
try{
await api('/api/config',{method:'POST',headers:{'Content-Type':'application/json'},body:document.getElementById('config-text').value});
message.textContent='Saved. Restart CrossMouse for identity, port, secret or layout changes.';
document.getElementById('config-text').dataset.dirty='';
clearError();
}catch(err){
message.textContent='Not saved';
showError(err);
}
}

async function requestHandoff(){
const deviceID=document.getElementById('handoff-target-select').value;
const message=document.getElementById('handoff-message');
if(!deviceID){message.textContent='Choose a connected peer';return}
message.textContent='Starting…';
try{
await api('/api/handoff',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({device_id:deviceID})});
message.textContent='Handoff started';
clearError();
}catch(err){
message.textContent='Handoff failed';
showError(err);
}
}

async function toggleConnection(){
const button=document.getElementById('connect-button');
const message=document.getElementById('connection-message');
const action=button.dataset.connected==='1'?'disconnect':'connect';
const body={action:action};
if(action==='connect')body.role=document.getElementById('role-select').value;
button.disabled=true;
message.textContent=action==='connect'?'Connecting…':'Disconnecting…';
try{
await api('/api/connection',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});
message.textContent=action==='connect'?'Connected':'Disconnected';
await refreshStatus();
clearError();
}catch(err){
message.textContent='Connection update failed';
showError(err);
}finally{
button.disabled=false;
}
}

async function toggleDebug(){
const input=document.getElementById('debug-toggle');
const message=document.getElementById('debug-message');
const enabled=input.checked;
message.textContent='Saving…';
try{
const result=await api('/api/debug',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({enabled:enabled})});
message.textContent=result.restart_required?'Saved; restart required':'Applied';
clearError();
}catch(err){
input.checked=!enabled;
message.textContent='Not saved';
showError(err);
}
}

function toggleSecretView(){
const field=document.getElementById('secret-field');
const button=document.getElementById('secret-view');
if(field.type==='password'){
field.type='text';button.textContent='Hide';
}else{
field.type='password';button.textContent='View';
}
}

async function copySecret(){
const field=document.getElementById('secret-field');
const message=document.getElementById('secret-message');
if(!field.value)await refreshSecret();
try{
if(navigator.clipboard&&navigator.clipboard.writeText)await navigator.clipboard.writeText(field.value);
else{field.select();if(!document.execCommand('copy'))throw new Error('Clipboard is unavailable');}
message.textContent='Copied';
clearError();
}catch(err){
message.textContent='Copy failed';
showError(err);
}
}

async function saveTopology(){
const message=document.getElementById('topology-message');
message.textContent='Saving…';
try{
const layout=collectTopology();
await api('/api/topology',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(layout)});
topologyLayout=layout;
message.textContent='Saved. Restart CrossMouse to apply the layout.';
clearError();
}catch(err){
message.textContent='Not saved';
showError(err);
}
}

document.querySelectorAll('#tabs button').forEach(function(button){
button.addEventListener('click',function(){setView(button.dataset.tab)});
});
document.getElementById('config-text').addEventListener('input',function(){this.dataset.dirty='1'});
document.getElementById('config-save').addEventListener('click',saveConfig);
document.getElementById('handoff-button').addEventListener('click',requestHandoff);
document.getElementById('connect-button').addEventListener('click',toggleConnection);
document.getElementById('debug-toggle').addEventListener('change',toggleDebug);
document.getElementById('secret-view').addEventListener('click',toggleSecretView);
document.getElementById('secret-copy').addEventListener('click',copySecret);
document.getElementById('topology-save').addEventListener('click',saveTopology);
document.getElementById('topology-add-monitor').addEventListener('click',function(){
const layout=collectTopology();
layout.monitors.push({id:'display-'+(layout.monitors.length+1),x:0,y:0,width:1920,height:1080,scale:1,rotation:0});
renderTopology(layout);
});
document.getElementById('topology-monitors').addEventListener('click',function(event){
const button=event.target.closest('button[data-remove-monitor]');
if(!button)return;
const layout=collectTopology();
const removed=layout.monitors[Number(button.dataset.removeMonitor)];
if(removed&&layout.neighbors)delete layout.neighbors[removed.id];
layout.monitors.splice(Number(button.dataset.removeMonitor),1);
renderTopology(layout);
});
setInterval(function(){
if(active==='status')refreshStatus().catch(showError);
if(active==='peers')refreshPeers().catch(showError);
if(active==='events')refreshLog().catch(showError);
},3000);
refreshStatus().catch(showError);
refreshPeers().catch(showError);
refreshLog().catch(showError);
refreshConfig().catch(showError);
refreshSecret().catch(showError);
})();
