const workspaceLexicon=new Map();
function workspaceWords(ru,en){const pair={ru,en};workspaceLexicon.set(ru,pair);workspaceLexicon.set(en,pair);return lang==='en'?en:ru;}
/* The personal-space shell is constructed from the approved navigation model.
   Application controllers continue to own their data and actions. */
function workspaceIcon(name){
 if(name==='bellOff')return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 3l18 18M6.3 6.3C6 7 6 8 6 9c0 5-3 6-3 8h14M9.3 2.7A6 6 0 0 1 18 8c0 3 .6 4.7 1.4 6M10 21h4"/></svg>';
 if(name==='phone')return designIcon('phone');
 if(name==='video')return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="6" width="13" height="12" rx="2"/><path d="m16 10 5-3v10l-5-3"/></svg>';
 if(name==='tree')return '<svg viewBox="0 0 32 40" fill="none" aria-hidden="true"><use href="/assets/tayga-tree.svg?v=1.0.0#tayga-tree"/></svg>';
 const paths={folder:'M3 5a2 2 0 0 1 2-2h5l3 4h6a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5Z',
  addressCard:'M5 4h14a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2ZM11 10a2.1 2.1 0 1 1-4.2 0 2.1 2.1 0 1 1 4.2 0ZM5.8 16c.4-3 5.8-3 6.2 0M15 10h3m-3 4h3',
  directoryBuilding:'M2 21h20M4 21V4a1 1 0 0 1 1-1h9a1 1 0 0 1 1 1v17m0-12h5v12M8 7h.5m3 0h.5M8 11h.5m3 0h.5m-4 10v-5h3v5',
  orgChart:'M9 3h6v5H9zM3 16h6v5H3zm12 0h6v5h-6zM12 8v4m-6 4v-4h12v4',
  device:'M4 4h16v12H4zM8 20h8M12 16v4',
  deskphone:'M9 5h11a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-2M4 3h3a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2ZM12 9h7m-7 4h.3m3.2 0h.3m3.2 0h.3M12 17h.3m3.2 0h.3m3.2 0h.3',
  clock:'M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20M12 6v6l4 2',
  plus:'M12 4v16M4 12h16',save:'M4 3h13l3 3v15H4zM8 3v7h8V3M8 21v-7h8v7',refresh:'M20 7v5h-5M4 17v-5h5M6 7a7 7 0 0 1 12-1l2 6M4 12l2 6a7 7 0 0 0 12-1',upload:'M12 20V4m-6 6 6-6 6 6M3 17v5h18v-5',download:'M12 3v14m-6-6 6 6 6-6M3 17v5h18v-5',delete:'M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7',send:'m3 3 19 9-19 9 4-9zM7 12h15',reply:'m9 5-7 7 7 7M2 12h12a7 7 0 0 1 7 7',tree:'m12 1-6 7h4L3 16h6l-7 7h20l-7-7h6l-7-8h4zM12 23v3',mail:'M3 5h18v14H3zM3 6l9 7 9-7',calendar:'M4 5h16v16H4zM8 2v6m8-6v6M4 10h16',contacts:'M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8M4 22v-2a8 8 0 0 1 16 0v2',tasks:'M4 3h16v18H4zM8 12l3 3 5-6',notes:'M5 3h14v18H5zM8 7h8M8 11h8M8 15h5',files:'M3 5h6l2 3h10v13H3z',chat:'M3 4h18v14H9l-6 4z',settings:'m9 3 6 0 1 4 4 1v6l-4 1-1 4H9l-1-4-4-1V8l4-1zM9 11a3 3 0 1 0 6 0 3 3 0 0 0-6 0',admin:'M12 2 3 6v6c0 5 9 10 9 10s9-5 9-10V6zM9 12l2 2 4-5',compose:'m16 3 5 5-12 12H4v-5zM14 5l5 5',collapse:'m12 7-5 5 5 5m6-10-5 5 5 5',back:'m9 5-7 7 7 7M2 12h20',search:'M10 3a7 7 0 1 0 0 14 7 7 0 0 0 0-14m5 12 6 6',bell:'M18 8a6 6 0 0 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9M10 21h4',more:'M12 4v.01M12 12v.01M12 20v.01',monitor:'M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h7v7h-7z',queue:'M4 3h16v18H4zM7 7h10M7 12h10M7 17h6',migration:'M3 7h16l-4-4m6 14H5l4 4',certificate:'M12 2a7 7 0 1 0 0 14 7 7 0 0 0 0-14M7 14l-2 8 7-4 7 4-2-8',server:'M3 3h18v7H3zM3 14h18v7H3zM7 6h1m-1 11h1',cos:'m12 2 10 5-10 5L2 7zM2 12l10 5 10-5M2 17l10 5 10-5',language:'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M3 12h18M12 3c-5 5-5 13 0 18 5-5 5-13 0-18',signature:'m15 3 6 6-12 12H3v-6zM3 21h18',security:'M6 10V7a6 6 0 0 1 12 0v3M4 10h16v12H4zM12 14v4',appearance:'M3 4h18v14H3zM8 22h8M12 18v4',filter:'M3 4h18l-7 8v8l-4-2v-6z',inbox:'M3 5h18v14H3zM3 12h5l2 3h4l2-3h5',sent:'m3 3 19 9-19 9 4-9zM7 12h15',drafts:'M6 3h8l4 4v14H6zM14 3v5h4',archive:'M3 3h18v5H3zM5 8v13h14V8M9 12h6',trash:'M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7',junk:'M12 3 3 7v5c0 5 9 9 9 9s9-4 9-9V7zM12 8v5m0 3h.01'};
 return '<svg viewBox="0 0 24 '+(name==='tree'?'27':'24')+'" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="'+(paths[name]||paths.settings)+'"/></svg>';
}
function workspaceFolderIcon(folder){const key=String(folder.role||folder.name||'').toLowerCase();return workspaceIcon(['inbox','sent','drafts','archive','trash','junk'].includes(key)?key:'folder')}
(() => {
 const shell=$('view-account'),oldNav=$('app-nav'),oldHeader=document.querySelector('.app-topbar');if(!shell||!oldNav)return;
 const desktop=matchMedia('(min-width:901px)'),words=workspaceWords;
 const main=document.querySelector('.app-main');main.className='workspace-main';shell.classList.add('workspace-shell');document.documentElement.classList.add('workspace-v1');
 const logout=$('btn-logout'),notify=$('btn-notify-perm'),folders=document.querySelector('#app-mail>.mail-folders');
 const extras=[...oldNav.querySelectorAll('#nav-admin button:not([data-app])')];
 const header=document.createElement('header');header.className='workspace-header';
 header.innerHTML='<button type="button" id="btn-nav-toggle" class="workspace-menu-toggle" aria-controls="app-nav" aria-label="'+words('Открыть меню','Open navigation')+'" aria-expanded="false">'+workspaceIcon('monitor')+'</button><div id="header-branding" class="workspace-brand"><span class="workspace-logo">'+workspaceIcon('tree')+'</span><img id="header-branding-image" class="hidden" alt=""><span class="header-branding-copy"><strong id="header-branding-name">Tayga Mail</strong></span></div><form class="workspace-search" role="search">'+workspaceIcon('search')+'<input id="workspace-search" type="search" autocomplete="off" aria-label="'+words('Поиск писем','Search mail')+'" placeholder="'+words('Поиск писем','Search mail')+'"></form><div class="workspace-header-actions"></div>';
 const nav=document.createElement('aside');nav.id='app-nav';nav.className='workspace-nav';nav.setAttribute('aria-label',words('Главное меню','Main navigation'));
 nav.innerHTML='<div class="nav-user" id="nav-user"><div class="nav-user-meta"><span class="workspace-greeting">'+words('Добро пожаловать,','Welcome,')+'</span><strong class="nav-user-email" id="nav-user-email"></strong><span class="nav-user-role" id="nav-user-role"></span></div></div>';
 const apps=document.createElement('nav');apps.className='workspace-app-links';const admins=document.createElement('nav');admins.id='nav-admin';admins.className='hidden workspace-admin-links';nav.append(apps,admins);
 function button(parent,app,ru,en,icon){const b=document.createElement('button');b.type='button';b.className='nav-btn';if(app)b.dataset.app=app;b.innerHTML='<span class="nav-ico">'+workspaceIcon(icon)+'</span><span>'+words(ru,en)+'</span>';b.onclick=()=>{showApp(app);setNavOpen(false)};parent.append(b);return b}
 const compose=button(apps,'mail','Написать','Compose','compose');compose.id='workspace-compose';compose.classList.add('workspace-compose');compose.removeAttribute('data-app');compose.onclick=()=>{setNavOpen(false);openCompose()};
 if(!mobileWorkspace)button(apps,'home','Главная','Home','tree');
 button(apps,'mail','Почта','Mail','mail');if(folders&&!mobileWorkspace){folders.className='workspace-mail-folders';apps.append(folders)}
 for(const row of [['calendar','Календарь','Calendar','calendar'],['contacts','Контакты','Contacts','contacts'],['tasks','Задачи','Tasks','tasks'],['notes','Заметки','Notes','notes'],['files','Файлы','Files','files'],['chat','Чат','Chat','chat']])button(apps,...row);
 if(!mobileWorkspace)button(apps,'vks','Встречи','Meetings','video');
 const appFooter=document.createElement('div');appFooter.className='workspace-nav-footer';apps.append(appFooter);const settings=button(appFooter,'profile','Настройки','Settings','settings');settings.id='workspace-settings-entry';const adminEntry=button(appFooter,'monitor','Администрирование','Administration','admin');adminEntry.id='workspace-admin-entry';
 for(const row of [['monitor','Обзор','Overview','monitor'],['backups','Резервные копии','Backups','download'],['sessions','Сессии','Sessions','key'],['devices','Устройства','Devices','device'],['tenants','Домены и пользователи','Domains & users','contacts'],['telephony','Телефония','Telephony','phone'],['sfu','Gomon / LiveKit','Gomon / LiveKit','video'],['outbound','Очередь','Mail queue','queue'],['antispam','Антиспам','Antispam','admin'],['maillog','Лог писем','Mail log','notes'],['migration','Миграция','Migration','migration'],['tls','Сертификаты','Certificates','certificate'],['mattermost','Mattermost','Mattermost','chat'],['server','Сервер','Server','server'],['cos','CoS','CoS','cos']])button(admins,...row);
 if(extras.length){const more=document.createElement('details');more.className='workspace-admin-more';const title=document.createElement('summary');title.textContent=words('Дополнительно','More');more.append(title,...extras);admins.append(more)}
 const adminFooter=document.createElement('div');adminFooter.className='workspace-nav-footer';admins.append(adminFooter);const back=button(adminFooter,'mail','К приложениям','Back to apps','back');back.id='workspace-apps-entry';
 const collapse=button(nav,null,'Свернуть','Collapse','collapse');collapse.id='sidebar-collapse';
 const tooltip=document.createElement('div');tooltip.id='sidebar-tooltip';tooltip.className='sidebar-tooltip';tooltip.hidden=true;tooltip.setAttribute('role','tooltip');document.body.append(tooltip);
 const headerActions=header.querySelector('.workspace-header-actions');
 if(mobileWorkspace) header.insertBefore($('app-topbar-title'),headerActions);
 const theme=oldHeader.querySelector('.color-mode-switch'),language=$('topbar-language');
 if(theme)headerActions.append(theme);
 if(language)headerActions.append(language);
 const phone=oldHeader.querySelector('#sip-phone-open'),supervisor=oldHeader.querySelector('#sip-supervisor-open');
 if(supervisor)headerActions.append(supervisor);
 oldHeader.replaceWith(header);oldNav.replaceWith(nav);
 notify.className='workspace-notify';headerActions.append(notify);updatePushButton();
 const menu=document.createElement('details');menu.className='workspace-profile-dropdown';menu.innerHTML='<summary id="workspace-profile" aria-label="'+words('Меню пользователя','User menu')+'"><span></span><i>⌄</i></summary><div class="workspace-profile-menu"></div>';header.querySelector('.workspace-header-actions').append(menu);
 for(const row of [['profile','Профиль','Profile','contacts'],['vks','Видеоконференции','Video meetings','chat'],['migration','Перенос данных','Import data','migration']]){const b=button(menu.lastElementChild,...row);b.addEventListener('click',()=>menu.open=false)}
 if(phone){
  phone.classList.add('nav-btn');
  phone.removeAttribute('data-i18n');
  phone.innerHTML='<span class="nav-ico">'+workspaceIcon('phone')+'</span><span data-i18n="sip_phone">'+t('sip_phone')+'</span>';
  phone.addEventListener('click',()=>menu.open=false);
  menu.lastElementChild.querySelector('[data-app="vks"]').after(phone);
 }
 menu.lastElementChild.append(logout);
 // Keep the account photo and notification status in view on narrow screens.
 if(!mobileWorkspace){
  const narrow=matchMedia('(max-width:740px)');
  if(supervisor)logout.before(supervisor);
  function fitHeader(){
   if(narrow.matches){
    if(theme)logout.before(theme);
   }else{
    if(theme)headerActions.prepend(theme);
   }
  }
  supervisor?.addEventListener('click',()=>menu.open=false);
  narrow.addEventListener('change',fitHeader);
  fitHeader();
 }
 header.querySelector('form').onsubmit=e=>{e.preventDefault();const query=$('workspace-search').value.trim();showApp('mail');$('mail-search').value=query;mailState.searchQ=query;mailState.offset=0;refreshMailMessages()};
 let collapsed=false;try{collapsed=localStorage.getItem('tayga.sidebarCollapsed')==='true'}catch{}
 const settingsApps=new Set(['profile','security','appearance','filters','language']);const adminApps=new Set(['monitor','backups','sessions','devices','tenants','outbound','antispam','maillog','migration','tls','mattermost','telephony','sfu','server','cos']);
 function hideTip(){tooltip.hidden=true;nav.querySelectorAll('[aria-describedby]').forEach(b=>b.removeAttribute('aria-describedby'))}
 function sync(){
  const active=document.querySelector('.app-page:not(.hidden)')?.id.replace('app-','')||'mail';const isAdmin=!!state.me?.is_admin;const area=isAdmin&&adminApps.has(active)?'admin':'apps';shell.dataset.workspaceArea=area;shell.dataset.workspaceApp=active;shell.classList.toggle('sidebar-collapsed',collapsed);apps.hidden=area==='admin';admins.hidden=area!=='admin';if(admins.classList.contains('hidden'))admins.classList.remove('hidden');adminEntry.hidden=!isAdmin;settings.classList.toggle('is-active',settingsApps.has(active));if(folders)folders.hidden=active!=='mail';
  if (!mobileWorkspace) {
    const mail = active === 'mail';
    compose.hidden = !mail;
    header.querySelector('.workspace-search').hidden = !mail;
    const name = $('header-branding-name');
    name.dataset.compact = String(!mail);
    const title = name.dataset.customName || (mail ? 'Tayga Mail' : 'Tayga');
    if (name.textContent !== title) name.textContent = title;
  }
  updateNavUser(state.me?.email || state.email, isAdmin);
  collapse.setAttribute('aria-expanded',String(!collapsed));collapse.lastElementChild.textContent=collapsed?words('Развернуть','Expand'):words('Свернуть','Collapse');
  nav.inert=!desktop.matches&&!shell.classList.contains('nav-open');nav.setAttribute('aria-hidden',String(nav.inert));if(desktop.matches){if(shell.classList.contains('nav-open'))shell.classList.remove('nav-open');$('nav-backdrop').hidden=true}
  nav.querySelectorAll('.nav-btn').forEach(b=>{b.setAttribute('aria-label',(b.lastElementChild?.textContent||b.textContent).trim());b.title=b.getAttribute('aria-label');if(b.classList.contains('is-active'))b.setAttribute('aria-current','page');else b.removeAttribute('aria-current')});
 }
 collapse.onclick=()=>{collapsed=!collapsed;localStorage.setItem('tayga.sidebarCollapsed',String(collapsed));hideTip();sync()};$('btn-nav-toggle').onclick=()=>{setNavOpen(!shell.classList.contains('nav-open'));sync()};
 nav.querySelectorAll('.nav-btn').forEach(b=>{const tip=()=>{hideTip();if(!desktop.matches||!collapsed)return;tooltip.textContent=b.getAttribute('aria-label');const r=b.getBoundingClientRect();tooltip.style.left=r.right+10+'px';tooltip.style.top=Math.min(r.top,innerHeight-44)+'px';tooltip.hidden=false;b.setAttribute('aria-describedby',tooltip.id)};b.onmouseenter=tip;b.onfocus=tip;b.onmouseleave=hideTip;b.onblur=hideTip});
 document.addEventListener('keydown',e=>{if(e.key==='Escape'){hideTip();menu.open=false;if(!desktop.matches){setNavOpen(false);sync()}}});document.addEventListener('click',e=>{if(!menu.contains(e.target))menu.open=false});desktop.addEventListener('change',()=>{setNavOpen(false);sync()});
 new MutationObserver(sync).observe(shell,{attributes:true,attributeFilter:['class']});document.querySelectorAll('.app-page').forEach(page=>new MutationObserver(sync).observe(page,{attributes:true,attributeFilter:['class']}));
 new MutationObserver(sync).observe(admins,{attributes:true,attributeFilter:['class']});
 const aliases={cal:'calendar',event:'calendar',contact:'contacts',people:'contacts',user:'contacts',theme:'appearance',lang:'language',mkdir:'files',compose:'compose',logout:'back'};document.querySelectorAll('.ico[data-ico],.nav-ico[data-ico]').forEach(el=>{el.innerHTML=workspaceIcon(aliases[el.dataset.ico]||el.dataset.ico)});
 // Place paging below the list; use the existing reader actions and controllers.
 const footer=document.createElement('div');footer.className='workspace-reader-footer';$('mail-reader').append(footer);
 sync();
})();
