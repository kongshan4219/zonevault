# 使用已安装的 Playwright/Chromium 检查真实构建产物；API 仅为合成响应。
import json,threading,pathlib,functools,http.server,os
from playwright.sync_api import sync_playwright
E=pathlib.Path(os.environ['PR23_REVIEW_DIR']).resolve()
E.mkdir(parents=True,exist_ok=True)
old_mode=os.environ.get('REVIEW_OLD_UI')=='1'
dist=pathlib.Path(os.environ.get('ZONEVAULT_REVIEW_DIST','internal/webui/dist')).resolve()
class Handler(http.server.SimpleHTTPRequestHandler):
 def do_GET(self):
  if self.path=='/s3-sync':self.path='/index.html'
  super().do_GET()
 def log_message(self,*args):pass
server=http.server.ThreadingHTTPServer(('127.0.0.1',0),functools.partial(Handler,directory=str(dist)))
threading.Thread(target=server.serve_forever,daemon=True).start()
target=dict(id='review-target',bucketId='review-bucket',bucketName='local-test',endpoint='http://synthetic.invalid',remoteBucket='synthetic-bucket',region='us-east-1',scheduleEnabled=False,scheduleIntervalMinutes=60,accessKeyId='SYNTHETIC',lastSyncAt=None,lastSyncFailed=False)
result=dict(isFirstSync=False,uploaded=1,downloaded=2,deletedLocal=1,deletedRemote=0,conflicts=[dict(key='conflict.txt',conflictCopyKey='conflict-copy.txt')],failed=[dict(key='a',reason='PUT response lost after commit')])
evidence=[]
with sync_playwright() as p:
 browser=p.chromium.launch(executable_path=os.environ.get('CHROMIUM_PATH','/usr/bin/chromium'),headless=True,args=['--no-sandbox'])
 for case in (['network'] if old_mode else ['network','internal','rejected','partial']):
  page=browser.new_page(viewport={'width':1440,'height':1100});calls=[];state={'run':case,'preview_error':False}
  def mock(route):
   path=route.request.url.split('/api/v1/')[-1];calls.append(path)
   if path=='auth/session':body=dict(username='review',isAdmin=False,isSuperAdmin=False,mustChangePassword=False)
   elif path=='s3-sync/targets':body={'items':[target]}
   elif path.endswith('/preview'):
    if state['preview_error']:route.abort('connectionreset');return
    body={**result,'failed':[]}
   elif path.endswith('/run'):
    mode=state['run']
    if mode=='network':route.abort('connectionreset');return
    if mode in ['internal','rejected']:
     route.fulfill(status=500 if mode=='internal' else 409,json={'error':{'code':'INTERNAL_ERROR' if mode=='internal' else 'SYNC_ALREADY_RUNNING','message':'synthetic failure'}});return
    body=result
   else:body={'items':[],'count':0,'total':0}
   route.fulfill(json=body)
  page.route('**/api/**',mock)
  page.goto(f'http://127.0.0.1:{server.server_port}/s3-sync')
  page.get_by_role('button',name='立即同步',exact=True).click();page.get_by_role('button',name='开始同步',exact=True).click()
  expected={'network':'同步结果无法确认','internal':'同步结果无法确认','rejected':'同步未能开始','partial':'同步部分失败'}[case]
  if old_mode:expected='同步未能开始'
  page.get_by_role('heading',name=expected,exact=True).wait_for()
  dialog=page.locator('.dialog-panel').last
  text=dialog.inner_text();hit=dialog.evaluate('(el)=>{let r=el.getBoundingClientRect();return el.contains(document.elementFromPoint(r.x+r.width/2,r.y+30))}')
  page.screenshot(path=str(E/f'ui-{case}.png'),full_page=True)
  evidence.append(dict(case=case,text=text,topmost=hit,calls=list(calls)))
  assert hit
  if old_mode:assert '本次同步未做任何改动，两侧数据都未被修改。' in text
  if not old_mode and case in ['network','internal']:
   assert '两侧可能已有部分改动' in text and '两侧数据都未被修改' not in text
   for retry in range(2):
    page.get_by_role('button',name='重试',exact=True).click();page.get_by_role('heading',name='同步重试确认',exact=True).wait_for()
    assert '上次同步结果无法确认' in page.locator('.dialog-panel').last.inner_text()
    state['run']='rejected' if retry==0 else 'internal'
    page.get_by_role('button',name='开始同步',exact=True).click();page.get_by_role('heading',name='同步结果无法确认',exact=True).wait_for()
   state['preview_error']=True
   page.get_by_role('button',name='重试',exact=True).click();page.get_by_role('heading',name='同步结果无法确认',exact=True).wait_for()
   evidence.append(dict(case=case+'-retries',text=page.locator('.dialog-panel').last.inner_text(),calls=list(calls)))
   page.screenshot(path=str(E/f'ui-{case}-retry.png'),full_page=True)
  if case=='partial':assert '未改动这些文件' not in text and '可能已有部分改动' in text and 'conflict-copy.txt' in text and 'PUT response lost' in text
  page.close()
 browser.close()
(E/'browser.json').write_text(json.dumps(evidence,ensure_ascii=False,indent=2))
server.shutdown()
print(json.dumps(evidence,ensure_ascii=False,indent=2))
