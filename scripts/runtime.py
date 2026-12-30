"""Check a user-chosen local runtime. Never installs packages or downloads models."""
import argparse,os,pathlib,shutil,subprocess,sys
def main():
    parser=argparse.ArgumentParser()
    parser.add_argument("--python",default=os.getenv("LOCALAI_PYTHON",sys.executable))
    parser.add_argument("--llama",default=os.getenv("LOCALAI_LLAMA_SERVER","llama-server"))
    parser.add_argument("--device",choices=["auto","cpu","metal","cuda","vulkan","rocm"],default="auto")
    parser.add_argument("--launch",type=pathlib.Path,help="Local AI Studio.app or LocalAIStudio.exe")
    args=parser.parse_args()
    py=shutil.which(args.python)
    llama=shutil.which(args.llama)
    if not py or not llama:parser.error("Select Python 3.10+ and llama-server with --python and --llama.")
    if sys.platform=="win32" and ("windowsapps" in py.lower() or args.device=="metal"):
        parser.error("Use an installed Python interpreter and a Windows device.")
    subprocess.run([py,"-I","-S","-c","import sys; assert sys.version_info>=(3,10);print(sys.version.split()[0])"],check=True,timeout=10)
    devices=subprocess.check_output([llama,"--list-devices"],stderr=subprocess.STDOUT,timeout=12,text=True)
    print(devices)
    if 'Available devices:' not in devices:parser.error("Expected a compatible llama.cpp server")
    if args.launch:
        target=args.launch.resolve()
        if sys.platform=="darwin":target=target/"Contents"/"MacOS"/"LocalAIStudio"
        if target.name not in ("LocalAIStudio","LocalAIStudio.exe") or not target.is_file():parser.error("Select the Studio launcher")
        env=dict(os.environ,LOCALAI_PYTHON=os.path.abspath(py),LOCALAI_LLAMA_SERVER=os.path.abspath(llama),LOCALAI_DEVICE=args.device)
        subprocess.Popen([str(target)],env=env)
if __name__=="__main__":main()
