import asyncio,websockets,json,time
async def main():
    async with websockets.connect("ws://192.168.86.158/ws") as ws:
        end=time.time()+90; last=None
        while time.time()<end:
            m=json.loads(await asyncio.wait_for(ws.recv(),6))
            if m.get('tp')=='evt:status' and 'ct' in m:
                s=(m.get('m'),m.get('tt'),round(m.get('pr',0),1),m.get('pw'),json.dumps(m.get('process')),[w['k'] for w in m.get('warn',[]) if w.get('a')])
                if s!=last: print(time.strftime('%T'),'mode',s[0],'tt',s[1],'pr',s[2],'pump',s[3],'proc',s[4],'warn',s[5],'ct',round(m['ct'],1),flush=True); last=s
            elif m.get('tp')!='evt:status': print(time.strftime('%T'),json.dumps(m)[:200],flush=True)
asyncio.run(main())
