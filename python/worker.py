#!/usr/bin/env python3
"""Local-only model process runner. No remote inference, no automatic weight downloads."""
import argparse, importlib.util, json, os, pathlib, signal, socket, subprocess, sys, time, urllib.request, tempfile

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
            result['torch_cuda']=bool(torch.cuda.is_available())
        except (ImportError,RuntimeError,OSError):
            result['mps']=False;result['cuda']=False
    print(json.dumps(result))

def resize_frame(frame, size, mode, device=None):
    """Real MetalFX spatial upscale on macOS, hardware bicubic on CUDA/MPS,
    and Lanczos fallback. Only generated frames are processed."""
    from PIL import Image
    if not isinstance(frame,Image.Image):frame=Image.fromarray(frame)
    if frame.size==size:return frame,"native"
    helper=pathlib.Path(__file__).with_name("MetalFXUpscale")
    if mode in ("auto","metalfx") and sys.platform=="darwin" and helper.is_file():
        try:
            with tempfile.TemporaryDirectory(prefix="studio-scale-") as tmp:
                src=pathlib.Path(tmp)/"in.rgba";dst=pathlib.Path(tmp)/"out.rgba"
                src.write_bytes(frame.convert("RGBA").tobytes())
                subprocess.run([str(helper),str(src),str(dst),str(frame.width),str(frame.height),str(size[0]),str(size[1])],check=True,capture_output=True,timeout=60)
                return Image.frombytes("RGBA",size,dst.read_bytes()).convert("RGB"),"MetalFX spatial"
        except (OSError,ValueError,subprocess.SubprocessError) as e:
            if mode=="metalfx":raise RuntimeError("MetalFX не поддерживает заданное разрешение") from e
    elif mode=="metalfx":raise RuntimeError("MetalFX доступен только на поддерживаемом Mac")
    if device in ("cuda","mps"):
        try:
            import numpy as np, torch
            import torch.nn.functional as F
            t=torch.from_numpy(np.array(frame.convert("RGB"),copy=True)).to(device).permute(2,0,1).unsqueeze(0).float()/255
            o=F.interpolate(t,size=(size[1],size[0]),mode="bicubic",align_corners=False).clamp(0,1)
            return Image.fromarray((o[0].permute(1,2,0)*255).byte().cpu().numpy()),device.upper()+" bicubic"
        except Exception:
            pass
    return frame.convert("RGB").resize(size,Image.Resampling.LANCZOS),"CPU Lanczos"

def write_scaled_video(frames,out,size,mode,device,fps):
    import imageio.v2 as imageio
    import numpy as np
    methods=set()
    with imageio.get_writer(str(out),fps=fps,macro_block_size=1,codec="libx264") as writer:
        for frame in frames:
            f,method=resize_frame(frame,size,mode,device)
            writer.append_data(np.array(f.convert("RGB")))
            methods.add(method)
    print("Upscaling:",", ".join(sorted(methods)),file=sys.stderr)

def visual(args, model, out):
    import torch
    from diffusers import StableDiffusionPipeline
    device='cuda' if torch.cuda.is_available() else 'mps' if torch.backends.mps.is_available() else 'cpu'
    dtype=torch.float16 if device in ('mps','cuda') else torch.float32
    options=dict(torch_dtype=dtype,local_files_only=True,use_safetensors=True)
    if args.fp16 or args.base:
        options['variant']='fp16'
    w=args.width or (512 if args.kind=='photo' else 384)
    h=args.height or (512 if args.kind=='photo' else 256)
    size=(args.output_width or w,args.output_height or h)
    with torch.inference_mode():
        if args.kind=='photo':
            pipe=StableDiffusionPipeline.from_pretrained(str(model),**options).to(device)
            pipe.enable_attention_slicing()
            frame=pipe(args.prompt,num_inference_steps=args.steps or 18,height=h,width=w).images[0]
            del pipe
            frame,method=resize_frame(frame,size,args.upscaler,device);frame.save(out)
            print("Upscaling:",method,file=sys.stderr)
            return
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
                        height=h,width=w,num_frames=8).frames[0]
            fps=8
        else:
            from diffusers import LTXPipeline
            pipe=LTXPipeline.from_pretrained(str(model),**options).to(device)
            pipe.vae.enable_tiling()
            frames=pipe(prompt=args.prompt,num_inference_steps=args.steps or 12,height=h,width=w,num_frames=25).frames[0]
            fps=12
        del pipe
        write_scaled_video(frames,out,size,args.upscaler,device,fps)

def generate(args):
    model=pathlib.Path(args.model).resolve();out=pathlib.Path(args.output).resolve()
    if not model.is_dir():raise RuntimeError('Local model directory required')
    if args.kind=='audio':
        if not args.reference or not args.consent:raise RuntimeError('Permission and a reference WAV are required')
        import wave
        ref=pathlib.Path(args.reference).resolve()
        with wave.open(str(ref),'rb') as wav:
            length=wav.getnframes()/wav.getframerate()
            if length<=0:raise RuntimeError('Reference WAV is empty')
        import numpy as np
        from mlx_audio.audio_io import write
        from mlx_audio.tts.utils import load_model
        m=load_model(str(model),lazy=True)
        if args.quant_bits in (4,6,8):
            import mlx.nn as nn
            import mlx.core as mx
            for net in (m.base_lm,m.residual_lm):
                nn.quantize(net,group_size=64,bits=args.quant_bits,class_predicate=lambda path,mod:isinstance(mod,nn.Linear) and mod.weight.shape[-1]%64==0)
                mx.eval(net.parameters())
            mx.clear_cache()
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
    s=sub.add_parser('generate');s.add_argument('--kind',choices=['photo','video','audio'],required=True);s.add_argument('--model',required=True);s.add_argument('--prompt',required=True);s.add_argument('--output',required=True);s.add_argument('--reference');s.add_argument('--consent',action='store_true');s.add_argument('--base');s.add_argument('--fp16',action='store_true');s.add_argument('--width',type=int);s.add_argument('--height',type=int);s.add_argument('--output-width',type=int);s.add_argument('--output-height',type=int);s.add_argument('--steps',type=int);s.add_argument('--upscaler',choices=['auto','metalfx','bicubic'],default='auto');s.add_argument('--quant-bits',type=int,choices=[0,4,6,8],default=0);s.set_defaults(func=generate)
    a=p.parse_args();a.func(a)
if __name__=='__main__':
    try:main()
    except Exception as e:print(f'Runtime error: {e}',file=sys.stderr);sys.exit(1)
