import Foundation
import Metal
import MetalFX

// Read one raw RGBA8 frame, scale using MetalFX's spatial scaler, write RGBA8.
// Inputs are private temporary files from Studio's own Python worker.
enum ScaleError: Error { case arguments, unsupported, data, gpu }
func run() throws {
    let a=CommandLine.arguments
    guard a.count==7,let w=Int(a[3]),let h=Int(a[4]),let ow=Int(a[5]),let oh=Int(a[6]),
          w>0,h>0,ow>=w,oh>=h,ow<=8192,oh<=8192 else {throw ScaleError.arguments}
    guard let device=MTLCreateSystemDefaultDevice(),MTLFXSpatialScalerDescriptor.supportsDevice(device),
          let queue=device.makeCommandQueue() else {throw ScaleError.unsupported}
    let pixels=try Data(contentsOf:URL(fileURLWithPath:a[1]))
    guard pixels.count==w*h*4 else {throw ScaleError.data}
    let d=MTLFXSpatialScalerDescriptor()
    d.inputWidth=w;d.inputHeight=h;d.outputWidth=ow;d.outputHeight=oh
    d.colorTextureFormat = .rgba8Unorm;d.outputTextureFormat = .rgba8Unorm
    d.colorProcessingMode = .perceptual
    guard let scaler=d.makeSpatialScaler(device:device) else {throw ScaleError.unsupported}
    let i=MTLTextureDescriptor.texture2DDescriptor(pixelFormat:.rgba8Unorm,width:w,height:h,mipmapped:false)
    i.storageMode = .shared;i.usage=scaler.colorTextureUsage
    let o=MTLTextureDescriptor.texture2DDescriptor(pixelFormat:.rgba8Unorm,width:ow,height:oh,mipmapped:false)
    o.storageMode = .private;o.usage=scaler.outputTextureUsage
    let row=((ow*4+255)/256)*256
    guard let input=device.makeTexture(descriptor:i),let output=device.makeTexture(descriptor:o),
          let result=device.makeBuffer(length:row*oh,options:.storageModeShared),
          let cmd=queue.makeCommandBuffer() else {throw ScaleError.gpu}
    pixels.withUnsafeBytes { p in input.replace(region:MTLRegionMake2D(0,0,w,h),mipmapLevel:0,withBytes:p.baseAddress!,bytesPerRow:w*4) }
    scaler.colorTexture=input;scaler.outputTexture=output
    scaler.inputContentWidth=w;scaler.inputContentHeight=h
    scaler.encode(commandBuffer:cmd)
    guard let blit=cmd.makeBlitCommandEncoder() else {throw ScaleError.gpu}
    blit.copy(from:output,sourceSlice:0,sourceLevel:0,sourceOrigin:MTLOrigin(x:0,y:0,z:0),sourceSize:MTLSize(width:ow,height:oh,depth:1),to:result,destinationOffset:0,destinationBytesPerRow:row,destinationBytesPerImage:row*oh)
    blit.endEncoding();cmd.commit();cmd.waitUntilCompleted()
    guard cmd.status == .completed else {throw ScaleError.gpu}
    var data=Data(capacity:ow*oh*4)
    for y in 0..<oh {data.append(result.contents().advanced(by:y*row).assumingMemoryBound(to:UInt8.self),count:ow*4)}
    try data.write(to:URL(fileURLWithPath:a[2]),options:.atomic)
}
do {try run()} catch {fputs("MetalFX spatial scaling unavailable: \(error)\n",stderr);exit(1)}
