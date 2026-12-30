#!/usr/bin/env python3
"""Local-only model process runner. No remote inference, no automatic weight downloads."""
import argparse, importlib.util, json, os, pathlib, signal, socket, subprocess, sys, time, urllib.request

HOME=pathlib.Path.home()
os.environ.update(HF_HUB_OFFLINE='1',TRANSFORMERS_OFFLINE='1',HF_HUB_DISABLE_TELEMETRY='1')

def serve(args):
    p=pathlib.Path(args.model).resolve()
    if not p.is_file() or p.suffix.lower()!='.gguf': raise RuntimeError('GGUF file unavailable')
    exe=pathlib.Path(args.llama)
    if not exe.is_file(): raise RuntimeError('llama-server not installed')
    with socket.socket() as sock:
        sock.bind(('127.0.0.1',0)); port=sock.getsockname()[1]
    cmd=[str(exe),'-m',str(p),'--host','127.0.0.1','--port',str(port),'--alias','local','--ctx-size',str(args.context),'--load-mode','mmap' if args.mapping=='true' else 'none','--parallel','1','--cache-ram','0','--ctx-checkpoints','2','--no-context-shift','--device',args.device,'--n-gpu-layers',args.layers,'--reasoning','off','--chat-template-kwargs','{"enable_thinking":false}','--no-webui','--offline','--api-key',args.key]
    for mm in sorted(p.parent.glob('mmproj*.gguf')):
        if mm.is_file():
            cmd.extend(['--mmproj',str(mm)])
            break
    print('llama device:',args.device,'layers:',args.layers,file=sys.stderr)
    proc=subprocess.Popen(cmd,stdout=subprocess.DEVNULL,stderr=sys.stderr)
    def stop(*_):
        if proc.poll() is None:
            proc.terminate()
            try: proc.wait(timeout=5)
            except subprocess.TimeoutExpired: proc.kill();proc.wait()
        raise SystemExit(0)
    if hasattr(signal,'SIGTERM'):signal.signal(signal.SIGTERM,stop)
    signal.signal(signal.SIGINT,stop)
    parent=os.getppid();started=time.monotonic()
    health=f'http://127.0.0.1:{port}/health'
    try:
        while time.monotonic()-started < 120:
            if proc.poll() is not None:
                if cmd[cmd.index('--device')+1]=='none':
                    raise RuntimeError('llama-server exited; inspect local runtime log')
                print('Selected device failed to start, retrying CPU once',file=sys.stderr)
                cmd[cmd.index('--device')+1]='none'
                cmd[cmd.index('--n-gpu-layers')+1]='0'
                proc=subprocess.Popen(cmd,stdout=subprocess.DEVNULL,stderr=sys.stderr)
                continue
            if os.getppid()!=parent: stop()
            try:
                with urllib.request.urlopen(urllib.request.Request(health,headers={'Authorization':'Bearer '+args.key}),timeout=1) as r:
                    if r.status==200:
                        print(json.dumps({'port':port,'pid':proc.pid,'startup_ms':round((time.monotonic()-started)*1000)}),flush=True);break
            except OSError: pass
            time.sleep(.04)
        else: raise RuntimeError('Model startup timed out')
        while proc.poll() is None and os.getppid()==parent:time.sleep(.4)
    finally: stop()

def probe(args):
    packages=('mlx_audio','numpy') if sys.platform=='darwin' else ('numpy',)
    if args.visual:
        packages=('torch','diffusers','PIL','transformers','imageio','imageio_ffmpeg','safetensors','accelerate')
    result={x:importlib.util.find_spec(x) is not None for x in packages}
    if args.visual and result.get('torch'):
        try:
            import torch
            result['mps']=bool(getattr(torch.backends,'mps',None) and torch.backends.mps.is_available())
            result['cuda']=bool(torch.cuda.is_available())
        except (ImportError,RuntimeError,OSError):
            result['mps']=False;result['cuda']=False
    print(json.dumps(result))

def visual(args, model, out):
    import torch
    from diffusers import StableDiffusionPipeline
    device='mps' if torch.backends.mps.is_available() else 'cpu'
    dtype=torch.float16 if device=='mps' else torch.float32
    options=dict(torch_dtype=dtype,local_files_only=True,use_safetensors=True)
    if args.fp16 or args.base:
        if device!='mps':
            raise RuntimeError('Для пакета FP16 нужен PyTorch MPS')
        options['variant']='fp16'
    with torch.inference_mode():
        if args.kind=='photo':
            pipe=StableDiffusionPipeline.from_pretrained(str(model),**options).to(device)
            pipe.enable_attention_slicing()
            pipe(args.prompt,num_inference_steps=18,height=512,width=512).images[0].save(out)
            return
        from diffusers.utils import export_to_video
        if args.base:
            from diffusers import AnimateDiffPipeline,MotionAdapter,EulerDiscreteScheduler
            from safetensors.torch import load_file
            with torch.device("meta"):
                adapter=MotionAdapter()
            weights=load_file(str(model/'animatediff_lightning_4step_diffusers.safetensors'),device='cpu')
            adapter.load_state_dict(weights,strict=True,assign=True)
            del weights
            pipe=AnimateDiffPipeline.from_pretrained(args.base,motion_adapter=adapter.to(dtype=dtype),**options)
            pipe.scheduler=EulerDiscreteScheduler.from_config(pipe.scheduler.config,timestep_spacing='trailing',beta_schedule='linear')
            pipe.enable_attention_slicing()
            pipe.vae.enable_slicing()
            pipe.unet.enable_forward_chunking(chunk_size=1,dim=1)
            pipe.to(device)
            frames=pipe(prompt=args.prompt,num_inference_steps=4,guidance_scale=1.0,
                        height=256,width=384,num_frames=8).frames[0]
            export_to_video(frames,str(out),fps=8)
        else:
            from diffusers import LTXPipeline
            pipe=LTXPipeline.from_pretrained(str(model),**options).to(device)
            pipe.vae.enable_tiling()
            frames=pipe(prompt=args.prompt,num_inference_steps=12,height=256,width=384,num_frames=25).frames[0]
            export_to_video(frames,str(out),fps=12)

def generate(args):
    model=pathlib.Path(args.model).resolve();out=pathlib.Path(args.output).resolve()
    if not model.is_dir():raise RuntimeError('Local model directory required')
    if args.kind=='audio':
        if not args.reference or not args.consent:raise RuntimeError('Permission and a reference WAV are required')
        import wave
        ref=pathlib.Path(args.reference).resolve()
        with wave.open(str(ref),'rb') as wav:
            length=wav.getnframes()/wav.getframerate()
            if not 1<=length<=30:raise RuntimeError('Reference WAV must be 1–30 seconds')
        import numpy as np
        from mlx_audio.audio_io import write
        from mlx_audio.tts.utils import load_model
        m=load_model(str(model))
        chunks=[];rates=set()
        for part in m.generate(text=args.prompt,ref_audio=str(ref)):
            chunk=np.asarray(part.audio,dtype=np.float32).reshape(-1)
            if chunk.size:chunks.append(chunk);rates.add(int(part.sample_rate))
        if not chunks or len(rates)!=1:raise RuntimeError('No valid audio generated')
        write(str(out),np.concatenate(chunks),rates.pop())
    elif args.kind in ('photo','video'):
        visual(args,model,out)
    else: raise RuntimeError('Unsupported modality')
    if not out.is_file() or out.stat().st_size==0:raise RuntimeError('No output')
    print(json.dumps({'ok':True,'bytes':out.stat().st_size}),flush=True)

def main():
    p=argparse.ArgumentParser();sub=p.add_subparsers(dest='cmd',required=True)
    s=sub.add_parser('serve');s.add_argument('--model',required=True);s.add_argument('--llama',required=True);s.add_argument('--key',required=True);s.add_argument('--context',type=int,default=4096);s.add_argument('--mapping',choices=['true','false'],default='true');s.add_argument('--device',default='none');s.add_argument('--layers',default='0');s.set_defaults(func=serve)
    s=sub.add_parser('probe'); s.add_argument('--visual',action='store_true');s.set_defaults(func=probe)
    s=sub.add_parser('generate');s.add_argument('--kind',choices=['photo','video','audio'],required=True);s.add_argument('--model',required=True);s.add_argument('--prompt',required=True);s.add_argument('--output',required=True);s.add_argument('--reference');s.add_argument('--consent',action='store_true');s.add_argument('--base');s.add_argument('--fp16',action='store_true');s.set_defaults(func=generate)
    a=p.parse_args();a.func(a)
if __name__=='__main__':
    try:main()
    except Exception as e:print(f'Runtime error: {e}',file=sys.stderr);sys.exit(1)
