/* Bridge original products and shortcuts in mail and chat. */
(function installMattermostProducts() {
  const workspace=window.tmsChatWorkspace;
  if(!workspace)return;
  const products=new Map();
  const language=()=>document.documentElement.lang==='en'?'en':'ru';
  const words=(ru,en)=>language()==='en'?en:ru;
  let catalogToken='',pending=null,openDialog=null;

  function syncTheme(iframe) {
    try {
      if(iframe.contentDocument?.documentElement){
        iframe.contentDocument.documentElement.dataset.taygaColor=document.documentElement.dataset.colorMode==='dark'?'dark':'light';
      }
    }catch{ /* Frames must be same-origin to inherit the theme. */ }
  }
  function frameURL(path) {
    const url=new URL(path,location.href);
    if(language()==='en')url.searchParams.set('lang','en');
    else url.searchParams.delete('lang');
    return url.pathname+url.search+url.hash;
  }
  function openFrame(product,path) {
    product.loadedLanguage=language();
    product.iframe.src=frameURL(path);
  }
  function relocalize(product) {
    const {iframe,url}=product;
    iframe.title=product.id==='boards'?words('Доски','Boards'):words('Сценарии','Playbooks');
    product.heading.textContent=iframe.title;
    product.linkAction.textContent=words('Привязка к пространству','Space link');
    if(!iframe.hasAttribute('src')||product.loadedLanguage===language())return;
    let current=iframe.getAttribute('src');
    try {
      const route=new URL(iframe.contentWindow.location.href);
      if(route.origin===location.origin&&(route.pathname===url||route.pathname.startsWith(url+'/')))current=route.href;
    }catch{ /* Keep the last same-origin route. */ }
    openFrame(product,current);
  }
  new MutationObserver(records=>{
    for(const product of products.values()){
      if(records.some(record=>record.attributeName==='lang'))relocalize(product);
      syncTheme(product.iframe);
    }
  }).observe(document.documentElement,{attributes:true,attributeFilter:['data-color-mode','lang']});

  function endSession(product){
    fetch(product.url.replace(/\/(boards|playbooks)$/,'/products/session'),{method:'DELETE',credentials:'same-origin',keepalive:true}).catch(()=>{});
  }
  function clear(){
    if(openDialog?.open)openDialog.close();
    for(const product of products.values()){endSession(product);workspace.unregister(product.id);}
    products.clear();catalogToken='';pending=null;
  }
  function refresh(){
    const token=state.tokens?.access_token||'';
    if(!token){clear();return Promise.resolve();}
    if(catalogToken===token)return Promise.resolve();
    if(pending?.token===token)return pending.promise;
    const request={token};
    pending=request;
    request.promise=(async()=>{
      try{
        const response=await fetch('/api/v4/tms/products',{headers:{Authorization:'Bearer '+token}});
        if(!response.ok)return;
        const list=await response.json();
        if(state.tokens?.access_token!==token||pending!==request)return;
        catalogToken=token;
        for(const [id,existing] of products){
          if(!list.some(item=>item.id===id&&item.url===existing.url&&item.user_id===existing.user_id)){
            endSession(existing);workspace.unregister(id);products.delete(id);
          }
        }
        for(const item of list){
          if(products.has(item.id))continue;
          if(!['boards','playbooks'].includes(item.id)||!new RegExp('^/mm/[a-z0-9]{26}/'+item.id+'$').test(item.url))continue;
          const section=document.createElement('section');section.id='app-'+item.id;section.className='app-page chat-product-page hidden';
          const iframe=document.createElement('iframe');iframe.title=item.title;iframe.className='chat-product-frame';iframe.referrerPolicy='same-origin';
          iframe.addEventListener('load',()=>syncTheme(iframe));
          const linkAction=button(words('Привязка к пространству','Space link'),()=>editSpaceLink(product));
          linkAction.classList.add("chat-product-space-link");
          const toolbar=element('header',undefined,'chat-product-bar');
          const heading=element('h3');
          toolbar.append(heading,linkAction);
          section.append(toolbar,iframe);
          workspace.register(item.id,{label:item.id==='boards'?'Доски':'Сценарии',section});
          const product={...item,section,iframe,heading,linkAction};products.set(item.id,product);relocalize(product);
        }
      }catch(error){console.warn('Tayga products discovery failed',error.message);}
      finally{if(pending===request)pending=null;}
    })();
    return request.promise;
  }

  function element(tag,text,className){
    const node=document.createElement(tag);if(text!==undefined)node.textContent=text;if(className)node.className=className;return node;
  }
  function button(text,handler){
    const node=element('button',text,'btn-secondary btn-sm');node.type='button';node.addEventListener('click',handler);return node;
  }
  function createTitle(id){
    return id==='boards'?words('Создать доску','Create board'):words('Создать сценарий','Create playbook');
  }
  async function scopedRequest(path,options,product,token) {
    const check=()=>{
      if(state.tokens?.access_token!==token||products.get(product.id)!==product)throw Error(words('Сессия изменилась','Session changed'));
    };
    check();
    const result=await api(product.url.slice(0,-product.id.length-1)+path,{...options,_guard:check});
    check();return result;
  }
  function productID(product,route) {
    const pattern=product.id==='boards'?/^\/team\/[a-z0-9]{26}\/([a-z0-9]{26,27})(?:\/|$)/:
      /^\/playbooks\/([a-z0-9]{26,27})(?:\/|$)/;
    return route.match(pattern)?.[1]||'';
  }
  function productRoute(product) {
    try {
      const current=new URL(product.iframe.contentWindow.location.href);
      return current.origin===location.origin&&current.pathname.startsWith(product.url+'/') ?
        current.pathname.slice(product.url.length) : '';
    } catch { return ''; }
  }
  function spaceSelector(product,form,status) {
    const space=document.createElement('select');
    const board=document.createElement('select');
    space.className=board.className='field-input';
    const spaceLabel=element('label',words('Общее пространство','Shared space'),'field-label');
    const boardLabel=element('label',words('Доска пространства','Space board'),'field-label');
    spaceLabel.append(space);boardLabel.append(board);
    boardLabel.hidden=true;
    space.add(new Option(words('Без привязки','No link'),''));
    form.append(spaceLabel,boardLabel);
    const token=state.tokens?.access_token;
    const check=()=>{if(state.tokens?.access_token!==token)throw Error(words('Сессия изменилась','Session changed'));};
    const items=id=>api('/api/v4/tms/space-products?space_id='+encodeURIComponent(id),{_guard:check});
    const load=api('/api/v1/files/spaces',{_guard:check}).then(async data=>{
      for(const entry of data.spaces){
        if(entry.tenant_id===data.tenant_id && ['write','manage'].includes(entry.rights))space.add(new Option(entry.name,entry.id));
      }
      return [...space.options].slice(1).map(option=>option.value);
    });
    load.catch(error=>{status.textContent=error.message;});
    let revision=0;
    async function loadBoards(){
      const attempt=++revision;
      const selected=space.value;
      board.replaceChildren(new Option(words('Только пространство','Space only'),''));
      boardLabel.hidden=product.id!=='playbooks'||!selected;
      if(boardLabel.hidden)return;
      board.disabled=true;
      try{
        for(const item of await items(selected)){
          if(attempt!==revision)return;
          if(item.kind==='boards')board.add(new Option(item.title,item.item_id));
        }
      } finally{if(attempt===revision)board.disabled=false;}
    }
    space.onchange=()=>loadBoards().catch(error=>{status.textContent=error.message;});
    const save=id=>api('/api/v4/tms/space-products',{method:'PUT',body:JSON.stringify({
      kind:product.id,item_id:id,space_id:space.value,board_id:space.value?board.value:''
    }),_guard:check});
    return {space,board,load,loadBoards,items,save};
  }
  async function editSpaceLink(product) {
    const id=productID(product,productRoute(product));
    if(!id){await askConfirm(words('Сначала откройте нужную доску или сценарий.','Open the board or playbook first.'));return;}
    if(openDialog?.open)return;
    const dialog=element('dialog',undefined,'mm-chat-dialog product-create-dialog');
    openDialog=dialog;
    const form=element('form');
    const status=element('p',undefined,'msg');
    status.setAttribute('role','status');
    form.append(element('h2',words('Привязка к пространству','Space link'),'heading'));
    const selection=spaceSelector(product,form,status);
    const save=element('button',words('Сохранить','Save'),'btn-spray');
    save.type='submit';save.disabled=true;
    const cancel=button(words('Отмена','Cancel'),()=>dialog.close());
    const controls=element('div',undefined,'actions');
    controls.append(cancel,save);form.append(status,controls);
    dialog.append(form);document.body.append(dialog);dialog.showModal();
    dialog.addEventListener('close',()=>{dialog.remove();if(openDialog===dialog)openDialog=null;},{once:true});
    form.onsubmit=async event=>{
      event.preventDefault();
      if(save.disabled||selection.board.disabled)return;
      save.disabled=true;
      try{await selection.save(id);dialog.close();}
      catch(error){status.textContent=error.data?.message||error.message;}
      finally{save.disabled=false;}
    };
    try{
      const spaces=await selection.load;
      const links=await Promise.all(spaces.map(selection.items));
      const current=links.flat().find(item=>item.kind===product.id&&item.item_id===id);
      if(current){
        selection.space.value=current.space_id;
        await selection.loadBoards();
        selection.board.value=current.board_id||'';
      }
      save.disabled=false;
    }catch(error){status.textContent=error.data?.message||error.message;}
  }
  async function openSpaceProducts(space) {
    const view=fileLibraryDialog(space.name+' · '+words('Доски и сценарии','Boards and playbooks'));
    const token=state.tokens?.access_token;
    const check=()=>{if(state.tokens?.access_token!==token)throw Error(words('Сессия изменилась','Session changed'));};
    try{
      await refresh();
      const items=await api('/api/v4/tms/space-products?space_id='+encodeURIComponent(space.id),{_guard:check});
      if(!view.dialog.open)return;
      const boards=new Map(items.filter(item=>item.kind==='boards').map(item=>[item.item_id,item.title]));
      for(const kind of ['boards','playbooks']){
        const rows=items.filter(item=>item.kind===kind&&products.has(kind));
        if(!rows.length)continue;
        view.body.append(element('h3',kind==='boards'?words('Доски','Boards'):words('Сценарии','Playbooks')));
        for(const item of rows){
          const suffix=item.board_id&&boards.has(item.board_id)?' · '+boards.get(item.board_id):'';
          view.body.append(button(item.title+suffix,()=>{
            check();
            const product=products.get(kind);
            if(!product)return;
            view.dialog.close();
            openFrame(product,product.url+item.route);
            showApp(kind);
          }));
        }
      }
      if(!items.length)view.status.textContent=words('В пространстве пока нет доступных досок и сценариев.','No available boards or playbooks in this space yet.');
    }catch(error){view.status.textContent=error.data?.message||error.message;}
  }
  function create(product,sourceTitle) {
    if(openDialog?.open)return;
    const token=state.tokens?.access_token;
    const dialog=element('dialog',undefined,'mm-chat-dialog product-create-dialog');
    openDialog=dialog;
    const form=element('form');
    const titleLabel=element('label',words('Название','Title'),'field-label');
    const title=element('input',undefined,'field-input');
    title.required=true;title.maxLength=120;title.value=sourceTitle.replace(/\s+/g,' ').trim().slice(0,120);
    titleLabel.append(title);
    const descriptionLabel=element('label',words('Описание','Description'),'field-label');
    const description=element('textarea',undefined,'field-input');description.rows=3;description.maxLength=1000;
    descriptionLabel.append(description);
    const controls=element('div',undefined,'actions');
    const cancel=button(words('Отмена','Cancel'),()=>dialog.close());
    const submit=element('button',words('Создать','Create'),'btn-spray');submit.type='submit';
    controls.append(cancel,submit);
    const status=element('p',undefined,'msg');status.setAttribute('role','status');
    form.append(element('h2',createTitle(product.id),'heading'),titleLabel,descriptionLabel);
    const selection=spaceSelector(product,form,status);
    let route='';
    form.append(status,controls);
    dialog.append(form);document.body.append(dialog);dialog.showModal();title.focus();title.select();
    dialog.addEventListener('close',()=>{dialog.remove();if(openDialog===dialog)openDialog=null;},{once:true});
    dialog.addEventListener('cancel',event=>{if(submit.disabled)event.preventDefault();});
    form.addEventListener('submit',async event=>{
      event.preventDefault();if(submit.disabled||selection.board.disabled||!title.value.trim())return;
      submit.disabled=cancel.disabled=true;status.textContent='';
      try{
        const call=(path,options)=>scopedRequest(path,options,product,token);
        if(!route){
          const {team}=await call('/products/bootstrap');
          route=await createProductItem(product.id,team.id,title.value.trim(),description.value.trim(),call);
          title.disabled=description.disabled=true;
        }
        if(selection.space.value){
          submit.textContent=words('Сохранить привязку','Save link');
          await selection.save(productID(product,route));
        }
        if(!dialog.open)return;
        dialog.close();
        openFrame(product,product.url+route);
        showApp(product.id);
      }catch(error){
        if(dialog.open)status.textContent=error.data?.message||error.data?.error||error.message;
      }finally{submit.disabled=cancel.disabled=false;}
    });
  }
  async function createProductItem(id,team,title,description,request){
    const post=body=>({method:'POST',body:JSON.stringify(body),headers:{'X-Requested-With':'XMLHttpRequest'}});
    const validID=value=>typeof value==='string'&&/^[a-z0-9]{26,27}$/.test(value);
    if(!validID(team))throw Error(words('Команда недоступна','Team is unavailable'));
    if(id==='playbooks'){
      const playbook=await request('/plugins/playbooks/api/v0/playbooks',post({
        title,description,team_id:team,public:false,reminder_timer_default_seconds:86400,
        checklists:[{title:words('Задачи','Tasks'),items:[]}],
      }));
      if(validID(playbook.id))return '/playbooks/'+playbook.id+'/outline';
    }else{
      const newID=prefix=>prefix+Array.from(crypto.getRandomValues(new Uint8Array(26)),n=>'abcdefghijklmnopqrstuvwxyz234567'[n&31]).join('');
      const boardID=newID('b'),statusID=newID('a'),now=Date.now();
      const result=await request('/plugins/focalboard/api/v2/boards-and-blocks',post({
        boards:[{id:boardID,title,description,showDescription:!!description,teamId:team,type:'P',minimumRole:'',isTemplate:false,properties:{},cardProperties:[{id:statusID,name:words('Статус','Status'),type:'select',options:[]}]}],
        blocks:[{id:newID('v'),boardId:boardID,parentId:boardID,schema:1,type:'view',title:words('Доска','Board view'),createAt:now,updateAt:now,fields:{viewType:'board',groupById:statusID}}],
      }));
      const board=result.boards?.[0];
      if(validID(board?.id))return '/team/'+team+'/'+board.id;
    }
    throw Error(words('Модуль не вернул идентификатор','The product did not return an ID'));
  }

  function appendActions(menu,{title,discuss}) {
    const group=element('div',undefined,'product-source-actions');
    const discussion=button(words('Начать обсуждение в чате','Start a chat discussion'),()=>{
      menu.closest('details')?.removeAttribute('open');
      void discuss();
    });
    const items=new Map(['boards','playbooks'].map(id=>[id,button(createTitle(id),()=>{
      menu.closest('details')?.removeAttribute('open');
      const product=products.get(id);if(product)create(product,title);
    })]));
    group.append(...items.values(),discussion);menu.append(group);
    function update(){
      for(const [id,item] of items){
        item.textContent=createTitle(id);
        item.hidden=!products.has(id);
      }
      discussion.textContent=words('Начать обсуждение в чате','Start a chat discussion');
    }
    const details=menu.closest('details');
    details?.addEventListener('toggle',()=>{if(details.open){update();void refresh().then(update);}});
    update();
  }
  function chatActions(source) {
    const details=element('details',undefined,'chat-source-menu');
    const summary=element('summary','⋯');
    summary.setAttribute('aria-label',words('Действия сообщения','Message actions'));
    const menu=element('div',undefined,'chat-source-menu-panel');
    details.append(summary,menu);appendActions(menu,source);return details;
  }
  window.tmsProductActions={appendActions,chatActions,openSpaceProducts};
  const previous=showApp;
  showApp=function(name){
    previous(name);void refresh();
    const product=products.get(name);
    if(product&&!product.iframe.hasAttribute('src'))openFrame(product,product.url);
  };
  window.addEventListener('tms-products-session-ended',clear);
  void refresh();
  window.addEventListener('storage',event=>{if(event.key==='tayga.tokens')void refresh();});
})();
