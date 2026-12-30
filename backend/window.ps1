$ErrorActionPreference='Stop'
Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes
[Console]::OutputEncoding=[Text.UTF8Encoding]::new($false)
$q=[Text.Encoding]::UTF8.GetString([Convert]::FromBase64String([Console]::ReadLine())) | ConvertFrom-Json
$w=$q.window;$a=$q.action
function Get-PinnedWindow {
 $e=[Windows.Automation.AutomationElement]::FromHandle([IntPtr][long]$w.id)
 $c=$e.Current;$r=$c.BoundingRectangle
 if($c.ProcessId -ne $w.pid -or $c.Name -cne $w.title -or $r.X -ne $w.bounds[0] -or $r.Y -ne $w.bounds[1] -or $r.Width -ne $w.bounds[2] -or $r.Height -ne $w.bounds[3]){throw 'Window changed'}
 return $e
}
$root=Get-PinnedWindow
$walker=[Windows.Automation.TreeWalker]::ControlViewWalker
$queue=[Collections.Queue]::new();$queue.Enqueue($root)
$rows=@();$target=$null;$n=0
while($queue.Count -and $n++ -lt 180 -and $rows.Count -lt 55){
 $node=$queue.Dequeue();$c=$node.Current
 if($c.IsPassword -or $c.ProcessId -ne $w.pid -or $c.IsOffscreen){continue}
 $child=$walker.GetFirstChild($node)
 while($null -ne $child -and $queue.Count -lt 180){$queue.Enqueue($child);$child=$walker.GetNextSibling($child)}
 $r=$c.BoundingRectangle;$role=$c.ControlType.ProgrammaticName
 if($role -notmatch '\.(Button|Edit|ScrollBar|List|Text|Document)$'){continue}
 $name=$c.Name;if($role -match 'Edit|Document'){$name=''}
 $rows+=@{role=$role;title=$name.Substring(0,[Math]::Min(72,$name.Length));x=[int]($r.X-$w.bounds[0]+$r.Width/2);y=[int]($r.Y-$w.bounds[1]+$r.Height/2)}
 if($r.Contains([double]($w.bounds[0]+$a.x),[double]($w.bounds[1]+$a.y)) -and (($a.kind -eq 'click' -and $role -match 'Button') -or ($a.kind -eq 'type_text' -and $role -match 'Edit') -or ($a.kind -eq 'scroll' -and $role -match 'List|Document'))){$target=$node}
}
if(!(Get-PinnedWindow).Equals($root)){throw 'Changed'}
if($a.kind -ne 'observe'){
 if(!$target -or $target.Current.IsPassword){throw 'Denied'}
 $p=$target;for($i=0;$i -lt 16 -and $p -and !$p.Equals($root);$i++){$p=$walker.GetParent($p)}
 if(!$p -or !$p.Equals($root)){throw 'Detached'}
 switch($a.kind){
 'click' {$target.GetCurrentPattern([Windows.Automation.InvokePattern]::Pattern).Invoke()}
 'type_text' {$target.GetCurrentPattern([Windows.Automation.ValuePattern]::Pattern).SetValue([string]$a.text)}
 'scroll' {$way='SmallIncrement';if($a.key -eq 'up'){$way='SmallDecrement'};$target.GetCurrentPattern([Windows.Automation.ScrollPattern]::Pattern).Scroll('NoAmount',$way)}
 default {throw 'Unsupported'}
 }
}
ConvertTo-Json -Compress -InputObject $rows